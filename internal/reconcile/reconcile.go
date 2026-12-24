// Package reconcile 把「微信侧授权方全量列表」与本地库对账。
//
// 它原来住在 cmd/admin-cli 里，本轮抽出来是因为管理端的「对账」页要用同一套逻辑 ——
// 两处各写一份，迟早会在四类标签的语义上漂移，而这四类里有两类**语义相反**
// （见 Label* 常量），漂移的代价是运维照着错误结论去联系全部商户重新授权。
package reconcile

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/releasecheck"
)

// 四类输出标签。
//
// [重要] 前两类**语义相反，文案刻意写死不可混**：
// NeedReauth 是"微信有、本地无凭据"，必须让商户重新授权，本命令补不回；
// MissingProfile 是"凭据完好、只缺账号信息"，**不需要商户做任何事**。
// 把后者说成前者，就是让这些商户白跑一趟重授权 —— 而那是本服务最不该发的指令。
const (
	LabelNeedReauth     = "需要商户重新授权"
	LabelVerify         = "建议核实"
	LabelMissingProfile = "可后续补拉账号信息"
)

// 分页参数。
const (
	// DefaultPageSize 是每页请求的授权方数量。
	DefaultPageSize = 500
	// DefaultMaxPages 是翻页安全阀，不是正常路径会触及的值：
	// 500 * 2000 = 100 万个授权方，远超本项目量级。它只防微信接口异常时死循环。
	DefaultMaxPages = 2000
)

// Result 是对账结果的分组。
//
// [重要] WxOnly/LocalOnly/Both 的「本地有没有」一律以**凭据是否存在**为判据
// （authorizer_token.refresh_token 非空），不是以 authorizer 账号信息行为判据：
// 两张表可能不同步（授权落库时账号信息失败只记 Warn），用账号信息行当判据会把有凭据的商户误报成需要重新授权。
type Result struct {
	WxOnly    []string // 微信侧有、本地无凭据 —— 需要商户重新授权（补不回 refresh_token）
	LocalOnly []string // 本地有凭据、微信侧无 —— 可能已取消授权但取消事件丢失，建议核实
	Both      int      // 两侧都有，只需计数
	// MissingProfile：本地有凭据、但 authorizer 表缺账号信息行 —— 凭据完好，**无需商户操作**。
	// 与 LocalOnly 可能重叠（既缺账号信息、微信侧又查不到），两类各自独立成立，不去重。
	MissingProfile []string
}

// Lister 是拉取微信侧授权方列表的能力（*wxopen.Client 天然满足）。
type Lister interface {
	GetAuthorizerList(ctx context.Context, componentToken, componentAppID string, offset, count int) ([]string, int, error)
}

// LocalReader 是对账需要的最小本地读取能力（*authorizer.Repository 天然满足）。
type LocalReader interface {
	ListAppIDsWithRefreshToken(ctx context.Context) ([]string, error)
	ListAppIDs(ctx context.Context) ([]string, error)
}

// LocalState 是本地两份列表：凭据列表与账号信息列表，两者含义完全不同。
type LocalState struct {
	CredentialAppIDs []string // authorizer_token 中 refresh_token 非空的 appid
	ProfileAppIDs    []string // authorizer 表中有账号信息行的 appid
}

// Diff 是纯函数：只做集合比较，不含任何 I/O。
//
// 三个入参都可能含重复 appid，这里按 set 语义天然去重，不会重复计数。
func Diff(wxAppIDs, credentialAppIDs, profileAppIDs []string) Result {
	wxSet := toSet(wxAppIDs)
	credSet := toSet(credentialAppIDs)
	profileSet := toSet(profileAppIDs)

	var result Result
	for id := range wxSet {
		if _, ok := credSet[id]; ok {
			result.Both++
		} else {
			result.WxOnly = append(result.WxOnly, id)
		}
	}
	for id := range credSet {
		if _, ok := wxSet[id]; !ok {
			result.LocalOnly = append(result.LocalOnly, id)
		}
		if _, ok := profileSet[id]; !ok {
			result.MissingProfile = append(result.MissingProfile, id)
		}
	}
	// map 遍历顺序不确定，排序让输出与测试断言可复现。
	sort.Strings(result.WxOnly)
	sort.Strings(result.LocalOnly)
	sort.Strings(result.MissingProfile)
	return result
}

func toSet(ids []string) map[string]struct{} {
	set := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		set[id] = struct{}{}
	}
	return set
}

func isTestAccount(id string) bool {
	_, ok := releasecheck.Lookup(id)
	return ok
}

// Compare 读本地两份列表并与微信侧比对。
//
// [重要] 凭据列表来自 ListAppIDsWithRefreshToken，账号信息列表来自 ListAppIDs，
// 两者不可对调：对调后 authorizer 表缺行（账号信息落库失败过）时就会把有凭据的商户
// 报成"需要商户重新授权"。
func Compare(ctx context.Context, wxAppIDs []string, local LocalReader) (Result, LocalState, error) {
	var state LocalState

	credentialAppIDs, err := local.ListAppIDsWithRefreshToken(ctx)
	if err != nil {
		return Result{}, state, fmt.Errorf("reconcile.Compare 读取本地授权方凭据列表: %w", err)
	}
	profileAppIDs, err := local.ListAppIDs(ctx)
	if err != nil {
		return Result{}, state, fmt.Errorf("reconcile.Compare 读取本地授权方账号信息列表: %w", err)
	}

	state = LocalState{
		CredentialAppIDs: slices.DeleteFunc(slices.Clone(credentialAppIDs), isTestAccount),
		ProfileAppIDs:    slices.DeleteFunc(slices.Clone(profileAppIDs), isTestAccount),
	}
	return Diff(wxAppIDs, state.CredentialAppIDs, state.ProfileAppIDs), state, nil
}

// FetchAllAppIDs 分页拉取微信侧全量已授权 appid。
//
// [重要] 终止条件不依赖微信返回的 total_count 字段（该字段仅用于展示）：
//   - 某一页返回条数 < pageSize：视为最后一页，正常结束
//   - 某一页返回 0 条：立即结束，不再继续翻页
//   - 翻页数达到 maxPages 安全阀：视为接口异常，**报错退出并且不返回部分结果**，
//     否则对账结论会错得离谱却看不出来
func FetchAllAppIDs(
	ctx context.Context, wx Lister, componentToken, componentAppID string, pageSize, maxPages int,
) ([]string, error) {
	var all []string
	offset := 0
	for page := 0; page < maxPages; page++ {
		appIDs, _, err := wx.GetAuthorizerList(ctx, componentToken, componentAppID, offset, pageSize)
		if err != nil {
			return nil, fmt.Errorf("reconcile.FetchAllAppIDs 拉取第 %d 页（offset=%d）: %w", page+1, offset, err)
		}
		if len(appIDs) == 0 {
			return slices.DeleteFunc(all, isTestAccount), nil
		}
		all = append(all, appIDs...)
		if len(appIDs) < pageSize {
			return slices.DeleteFunc(all, isTestAccount), nil
		}
		offset += len(appIDs)
	}
	return nil, fmt.Errorf(
		"reconcile.FetchAllAppIDs 翻页超过安全上限 %d 页（每页 %d 条），疑似接口异常，已中止",
		maxPages, pageSize)
}

// Report 是一次完整对账的结论：分组结果 + 三个总数。
//
// 总数是必需的而不是"顺手带的"：只看分组会漏掉最该警觉的一种情形 ——
// 微信侧返回 0 个（接口异常或换了服务商 appid），此时 LocalOnly 会把
// **全部**本地账号列成"建议核实"，而三个总数一摆出来就一眼看得出是拉取有问题。
type Report struct {
	Result
	WxTotal              int
	LocalCredentialTotal int
	LocalProfileTotal    int
	// Backfill 是补齐结果；**只读对账（Run）时为 nil**。
	// 用指针而不是零值结构体，是为了让"没做补齐"与"做了补齐但一个都没成"在结果里区分得开。
	Backfill *BackfillResult
}

// Run 走完整条对账：拉微信侧全量 → 与本地两份列表比对。
func Run(
	ctx context.Context, wx Lister, local LocalReader, componentToken, componentAppID string,
) (*Report, error) {
	wxAppIDs, err := FetchAllAppIDs(ctx, wx, componentToken, componentAppID, DefaultPageSize, DefaultMaxPages)
	if err != nil {
		return nil, err
	}
	diff, state, err := Compare(ctx, wxAppIDs, local)
	if err != nil {
		return nil, err
	}
	return &Report{
		Result:               diff,
		WxTotal:              len(wxAppIDs),
		LocalCredentialTotal: len(state.CredentialAppIDs),
		LocalProfileTotal:    len(state.ProfileAppIDs),
	}, nil
}

// Refresher 把一个授权方的账号信息拉成最新并落库（*authflow.Service 天然满足）。
type Refresher interface {
	RefreshProfile(ctx context.Context, appID string) error
}

// BackfillFailure 是单个授权方补齐失败的记录。
//
// Reason 是错误的文本形式而非 error：它要经 JSON 送到管理端页面上。
// 微信接口错误由 wxopen.APIError 承载（只含 errcode+errmsg，不含凭据），其余
// 错误来自本地库操作，同样不含凭据——补齐这条路径上根本没碰过 token。
type BackfillFailure struct {
	AppID  string
	Reason string
}

// BackfillResult 是一次补齐的结果。三类分开，因为该做的事完全不同：
// Refreshed 无需动作；Failed 要看原因（多半是微信接口临时失败，重跑即可）；
// Skipped 是「本地有凭据但微信侧查不到」，拉必失败，不浪费一次调用，
// 该做的是核实商户是否已取消授权 —— 与 LabelVerify 指向同一批账号。
type BackfillResult struct {
	Refreshed []string
	Failed    []BackfillFailure
	Skipped   []string
}

// Backfill 把 appIDs 逐个拉成最新。
//
// [重要] 单个失败不中断整趟：对账的价值就是把全貌摆出来，一个账号的微信调用失败
// 不该让另外两个的结论也看不见。失败逐条收集，由调用方一并呈现。
//
// 逐个串行、不并发：本项目量级是个位数账号，并发只会让微信接口的频率限制更难判断，
// 而失败原因是运维要逐条读的东西，交错的日志反而更难对上。
func Backfill(ctx context.Context, r Refresher, appIDs []string) BackfillResult {
	var out BackfillResult
	for _, id := range appIDs {
		if err := r.RefreshProfile(ctx, id); err != nil {
			out.Failed = append(out.Failed, BackfillFailure{AppID: id, Reason: err.Error()})
			continue
		}
		out.Refreshed = append(out.Refreshed, id)
	}
	sort.Strings(out.Refreshed)
	sort.Slice(out.Failed, func(i, j int) bool { return out.Failed[i].AppID < out.Failed[j].AppID })
	return out
}

// RunAndBackfill 走完整条对账，随后把**两侧都有**的账号全部拉成最新。
//
// 为什么是"两侧都有"而不是"只补缺账号信息的"：账号信息是可再生数据，商户改了昵称、
// 换了认证类型、调整了权限集，本地只有等 updateauthorized 回调才知道，而那个回调会丢。
// 对账本来就是为补观测缺口而生的，顺手把全部账号刷成最新才算对得起"对账"两个字。
// 微信调用量是账号数级别（本项目个位数），可忽略。
//
// 为什么跳过 LocalOnly（本地有凭据、微信侧无）：api_get_authorizer_info 对未授权的
// 账号必然失败，拉了只会把一堆预期内的失败塞进结果里，掩盖真正该看的那几条。
func RunAndBackfill(
	ctx context.Context, wx Lister, local LocalReader, r Refresher, componentToken, componentAppID string,
) (*Report, error) {
	report, err := Run(ctx, wx, local, componentToken, componentAppID)
	if err != nil {
		return nil, err
	}

	// Both 只是个计数，这里要的是那批 appid 本身：凭据列表减去「微信侧没有的」即是。
	localOnly := toSet(report.LocalOnly)
	credentials, err := local.ListAppIDsWithRefreshToken(ctx)
	if err != nil {
		return nil, fmt.Errorf("reconcile.RunAndBackfill 读取本地授权方凭据列表: %w", err)
	}
	var refreshable []string
	var skipped []string
	for _, id := range credentials {
		if isTestAccount(id) {
			continue
		}
		if _, ok := localOnly[id]; ok {
			skipped = append(skipped, id)
			continue
		}
		refreshable = append(refreshable, id)
	}
	sort.Strings(refreshable)
	sort.Strings(skipped)

	backfill := Backfill(ctx, r, refreshable)
	backfill.Skipped = skipped
	report.Backfill = &backfill
	return report, nil
}
