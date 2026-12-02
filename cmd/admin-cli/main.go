// Command admin-cli 是运维命令行工具。
//
// [重要] 所有一次性脚本、运维工具、数据回填命令统一作为本程序的子命令，
// 禁止新建独立 cmd/<name>/main.go 二进制——少一个部署产物，且共用 .env 与依赖装配。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/systemconfig"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "admin-cli: %v\n", err)
		os.Exit(1)
	}
}

func usage() string {
	return `usage: admin-cli <command> [flags]

commands:
  import-legacy --schema <老库schema> [--dry-run] [--force]
        从老服务（fast-wx-cms）库导入存量授权方的 refresh_token。
        连接参数复用本服务配置，只需指定 schema 名。
        [重要] 必须在 Java 侧打开 use-wx-component 之前跑完。
        默认增量补齐、可安全重跑：本地已有非空 refresh_token 的授权方一律跳过，
        不会用老库的陈旧值覆盖。仅当确需强制覆盖时才加 --force。

  sync-authorizers [--dry-run]
        拉取微信侧全量已授权 appid，与本地库对账，报告"微信有本地无 / 本地有微信无 / 两侧都有"。
        [重要] api_get_authorizer_list 只返回 appid 列表、不返回 refresh_token：
        本命令能发现"微信侧有而本地没有"的授权方，但补不回凭据——缺的那些只能让商户重新授权。
        用途是补上一个观测缺口：老服务只在授权回调那一刻记录授权方，回调丢了就永久缺一条且无从发现。
        当前实现本就只读，--dry-run 只是为将来可能加入的自动补齐预留的开关，目前不改变行为。
`
}

func run() error {
	if len(os.Args) < 2 {
		fmt.Print(usage())
		return errors.New("缺少子命令")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger, err := config.NewLogger(cfg.Log)
	if err != nil {
		return err
	}
	slog.SetDefault(logger)

	ctx := context.Background()

	db, err := database.Open(ctx, cfg.DB)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }() //nolint:errcheck // 进程退出时释放连接池，关闭错误无处可报

	mc, err := cache.New(ctx, cfg.Cache)
	if err != nil {
		return err
	}
	ids := idgen.New(mc, cfg.IDGen.Offset, cfg.IDGen.Step)

	// 服务商凭据不再来自环境变量：从 system_config 读出并解密。
	// 未初始化时直接退出——CLI 没有初始化向导，装配不出任何要打微信的东西。
	box, err := secretbox.New(cfg.Security.EncryptionKey)
	if err != nil {
		return err
	}
	sysCfgSvc := systemconfig.NewService(systemconfig.NewRepository(db, ids), box)
	cred, _, err := sysCfgSvc.Load(ctx)
	if err != nil {
		if errors.Is(err, systemconfig.ErrNotInitialized) {
			// %w 而不是丢掉 err：哨兵要留在链上，否则上层再想分流就只能比字符串。
			return fmt.Errorf("请先启动 server 并通过 /setup 完成初始化: %w", err)
		}
		return err
	}

	switch os.Args[1] {
	case "import-legacy":
		return importLegacy(ctx, cfg, db, ids, logger, os.Args[2:])
	case "sync-authorizers":
		return syncAuthorizers(ctx, cred, db, mc, ids, logger, os.Args[2:])
	default:
		fmt.Print(usage())
		return fmt.Errorf("未知子命令 %q", os.Args[1])
	}
}
