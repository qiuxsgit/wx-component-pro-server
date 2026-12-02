package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log/slog"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/reconcile"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// 对账的比对与分页逻辑住在 internal/reconcile：管理端的「对账」页要用同一套。
// 两处各写一份，四类标签的语义迟早漂移，而其中两类**语义相反**。
// 下面这几个薄包装保留了原有的本地名字，调用点与既有测试都不必改。

const (
	authorizerPageSize = reconcile.DefaultPageSize
	authorizerMaxPages = reconcile.DefaultMaxPages
)

type authorizerLister = reconcile.Lister

type authorizerDiffResult = reconcile.Result

func diffAuthorizerAppIDs(wxAppIDs, credentialAppIDs, profileAppIDs []string) authorizerDiffResult {
	return reconcile.Diff(wxAppIDs, credentialAppIDs, profileAppIDs)
}

type localAuthorizerReader = reconcile.LocalReader

// localAuthorizerState 是本地两份列表：凭据列表与账号信息列表，两者含义完全不同。
type localAuthorizerState struct {
	credentialAppIDs []string // authorizer_token 中 refresh_token 非空的 appid
	profileAppIDs    []string // authorizer 表中有账号信息行的 appid
}

func reconcileAuthorizers(ctx context.Context, wxAppIDs []string, local localAuthorizerReader) (authorizerDiffResult, localAuthorizerState, error) {
	diff, state, err := reconcile.Compare(ctx, wxAppIDs, local)
	return diff, localAuthorizerState{
		credentialAppIDs: state.CredentialAppIDs,
		profileAppIDs:    state.ProfileAppIDs,
	}, err
}

func fetchAllAuthorizerAppIDs(ctx context.Context, wx authorizerLister, componentToken, componentAppID string, pageSize, maxPages int) ([]string, error) {
	return reconcile.FetchAllAppIDs(ctx, wx, componentToken, componentAppID, pageSize, maxPages)
}

// syncAuthorizers 是 admin-cli sync-authorizers 子命令：拿微信侧授权方全量 appid 列表
// 与本地库对账。
//
// [重要] 「本地有没有」以 **authorizer_token.refresh_token 非空** 为判据，不是以
// authorizer 账号信息行为判据。设计文档 §8 明文规定「缺 authorizer_token 行的账号即需重新授权」。
// 拿账号信息行当判据是致命错误：存量迁移 admin-cli import-legacy 只写 authorizer_token，
// 迁移完成后 authorizer 表可能一行都没有——那样本命令会把全部存量商户列进"需要重新授权"，
// 而运维没有第二个信息源去质疑它，照单执行就是全量商户重授权，正是整个迁移要避免的结局。
//
// [重要] 这个命令能发现什么、不能发现什么：api_get_authorizer_list 只返回 appid 列表，
// 不返回 refresh_token。所以它能告诉你"微信侧有而本地没有凭据"的授权方，但补不回凭据——
// 缺的那些只能让商户重新授权，本命令不做、也做不到自动补齐。
// 账号信息则相反：缺了随时能拉回来，所以单列一类，与"需要重新授权"严格分开输出。
// 为什么需要它：老服务只在授权回调那一刻记录授权方，回调丢了就永久缺一条且无从发现；
// 这个命令是为了补上这个观测缺口。
//
// 当前实现本就只读（不写库），--dry-run 是为将来可能加入的自动补齐预留的开关，目前不改变行为。
func syncAuthorizers(ctx context.Context, cred config.ComponentConfig, db *sql.DB, mc cache.Cache, ids *idgen.Generator, logger *slog.Logger, args []string) error {
	fs := flag.NewFlagSet("sync-authorizers", flag.ContinueOnError)
	dryRun := fs.Bool("dry-run", false, "只报告不写库（当前实现本就只读，保留该标志以便将来加自动补齐）")
	if err := fs.Parse(args); err != nil {
		return err
	}

	wx := wxopen.NewClient()
	componentRepo := component.NewRepository(db, ids)
	// onRefresh 传 nil：审计流水回答的是「谁来申请了令牌」，而 CLI 是运维手工动作，
	// 有命令行历史与本命令自己的日志可查，不必混进那张表。
	componentTokenSvc := component.NewTokenService(componentRepo, mc, wx, cred, logger, nil)

	compToken, err := componentTokenSvc.Token(ctx)
	if err != nil {
		return fmt.Errorf("sync-authorizers: 取服务商令牌: %w", err)
	}

	wxAppIDs, err := fetchAllAuthorizerAppIDs(ctx, wx, compToken, cred.AppID, authorizerPageSize, authorizerMaxPages)
	if err != nil {
		return err
	}

	// 判据是凭据在不在，不是账号信息行在不在——理由见 reconcileAuthorizers 的注释。
	diff, state, err := reconcileAuthorizers(ctx, wxAppIDs, authorizer.NewRepository(db, ids))
	if err != nil {
		return err
	}

	// appid 不是凭据，可以打日志；refresh_token/access_token 全程未在本命令中出现过日志路径。
	logger.Info("sync-authorizers 完成",
		"dry_run", *dryRun,
		"wx_total", len(wxAppIDs), "local_credential_total", len(state.credentialAppIDs),
		"local_profile_total", len(state.profileAppIDs),
		"wx_only", len(diff.WxOnly), "local_only", len(diff.LocalOnly),
		"missing_profile", len(diff.MissingProfile), "both", diff.Both)

	fmt.Printf("对账完成（dry-run=%v，本命令本就只读，此标志预留给将来自动补齐）：微信侧 %d 个，本地持有凭据 %d 个（其中 %d 个已有账号信息），两侧都有 %d 个\n",
		*dryRun, len(wxAppIDs), len(state.credentialAppIDs),
		len(state.credentialAppIDs)-len(diff.MissingProfile), diff.Both)

	if len(diff.WxOnly) == 0 {
		fmt.Println("[需要商户重新授权] 无缺失")
	} else {
		fmt.Printf("[需要商户重新授权] 微信侧有、本地无 refresh_token %d 个 —— 凭据不可再生，本命令无法补回，只能让商户重新授权：\n", len(diff.WxOnly))
		for _, id := range diff.WxOnly {
			fmt.Println("  " + id)
		}
	}

	if len(diff.LocalOnly) == 0 {
		fmt.Println("[建议核实] 无异常")
	} else {
		fmt.Printf("[建议核实] 本地有 refresh_token、微信侧无 %d 个 —— 可能已取消授权但取消事件丢失：\n", len(diff.LocalOnly))
		for _, id := range diff.LocalOnly {
			fmt.Println("  " + id)
		}
	}

	// 这一类**不是**"需要重新授权"：凭据完好，只是账号信息还没拉过（存量迁移只导入凭据）。
	// 文案必须与上面的第一类划清界限，避免运维误读成需要联系商户。
	if len(diff.MissingProfile) == 0 {
		fmt.Println("[可后续补拉账号信息] 无缺失")
	} else {
		fmt.Printf("[可后续补拉账号信息] 本地有 refresh_token 但缺账号信息 %d 个 —— 凭据完好，**无需商户重新授权**，后续拉一次授权方信息即可补齐：\n", len(diff.MissingProfile))
		for _, id := range diff.MissingProfile {
			fmt.Println("  " + id)
		}
	}

	return nil
}
