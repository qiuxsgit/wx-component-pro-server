package analytics

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type Store interface {
	Accounts(context.Context, Filter) ([]Account, error)
	Read(context.Context, []Account, []string, string, string) error
	ReadStatus(context.Context, []Account, []string, string, string) error
	Save(context.Context, Account, Day) error
}
type Service struct {
	Store  Store
	Cache  cache.Cache
	Tokens interface {
		Token(context.Context, string) (string, error)
	}
	OA interface {
		Analytics(context.Context, any, any) error
	}
	Client *wxopen.Client
}

func (f *Filter) validate(route string) error {
	yesterday := time.Now().In(zone).AddDate(0, 0, -1).Format(time.DateOnly)
	if f.End == "" {
		f.End = yesterday
	}
	if f.Days == 0 {
		f.Days = 14
	}
	if f.Page == 0 {
		f.Page = 1
	}
	if f.Limit == 0 {
		f.Limit = 20
	}
	if _, err := time.Parse(time.DateOnly, f.End); err != nil || f.End > yesterday || !slices.Contains([]int{7, 14, 30}, f.Days) || f.Page < 1 || f.Page > 1000000 || f.Limit < 1 || f.Limit > 100 || !slices.Contains([]string{"", "mp", "oa"}, f.Kind) || f.Scope != "" && f.Scope != "ads" {
		return ErrInput
	}
	target := ""
	switch {
	case strings.Contains(route, "metrics/") || route == "trend" || route == "ads/trend":
		if strings.Contains(route, "metrics/") {
			_, f.Metric, _ = strings.Cut(route, "metrics/")
		}
		k := kindOf(f.Metric)
		if k == "" || (k == "ads") != strings.HasPrefix(route, "ads/") {
			return ErrInput
		}
		target = "mp"
		if k == "oa" || k == "fans" {
			target = "oa"
		}
	case strings.HasPrefix(route, "ads/") || f.Scope == "ads" && strings.HasPrefix(route, "sync"):
		target = "mp"
		if strings.HasPrefix(route, "ads/settlement-totals/") && !slices.Contains([]string{"revenue", "penalty", "settled"}, f.Metric) {
			return ErrInput
		}
		if route == "ads/contributions" && f.Group != "" && f.Group != "account" && f.Group != "slot" {
			return ErrInput
		}
	case route == "articles" || route == "follow-sources":
		target = "oa"
	case route == "engagement" || route == "retention" || route == "pages" || route == "portrait":
		target = "mp"
	case route == "accounts" || strings.HasPrefix(route, "sources/"):
		if f.Kind == "" {
			target = "mp"
		}
	}
	if target != "" {
		if f.Kind != "" && f.Kind != target {
			return ErrInput
		}
		f.Kind = target
	}
	if (strings.HasSuffix(route, "/evidence") || route == "ads/efficiency" || route == "ads/settlements/:id") && f.AppID == "" {
		return ErrInput
	}
	if !f.allowed(route) || !f.MP && f.Rule == "traffic_income" {
		return tenant.ErrForbidden
	}
	return nil
}
func (f Filter) kinds(route string) []string {
	switch {
	case strings.Contains(route, "metrics/") || route == "trend" || route == "ads/trend":
		return []string{kindOf(f.Metric)}
	case strings.HasPrefix(route, "ads/settlement"):
		return []string{"settlements"}
	case route == "ads/inventory":
		return []string{"inventory"}
	case route == "ads/units":
		return []string{"units"}
	case route == "ads/efficiency" || strings.HasPrefix(route, "ads/insights") && f.MP:
		return []string{"ads", "mp"}
	case strings.HasPrefix(route, "ads/"):
		return []string{"ads"}
	case route == "articles" || route == "portrait" || route == "retention" || route == "pages":
		return []string{route}
	case route == "engagement":
		return []string{"mp"}
	case route == "follow-sources":
		return []string{"fans"}
	case strings.HasPrefix(route, "sources/"):
		if f.Kind == "oa" {
			return []string{"oa"}
		}
		return []string{"sources"}
	case route == "accounts":
		if f.Kind == "oa" {
			return []string{"oa", "fans"}
		}
		return []string{"mp"}
	}
	var keys []string
	if f.MP && f.Kind != "oa" && f.Scope != "ads" {
		keys = append(keys, "mp", "sources")
	}
	if f.OA && f.Kind != "mp" && f.Scope != "ads" {
		keys = append(keys, "oa", "fans")
	}
	if f.Ads && f.Kind != "oa" && (f.Scope == "ads" || route == "insights") {
		keys = append(keys, "ads")
	}
	return keys
}
func (f Filter) visible(a Account, route string) bool {
	if a.Type == 1 {
		return f.OA && f.Kind != "mp"
	}
	allowAds := strings.HasPrefix(route, "ads/") || f.Scope == "ads" || route == "insights"
	return (f.MP || allowAds && f.Ads) && f.Kind != "oa"
}
func (s *Service) Query(ctx context.Context, f Filter, route string) (Result, error) {
	// 自营与代运营使用相同的展示契约，只有持久化类别和上游接口不同。
	if strings.HasPrefix(route, "publisher/") {
		f.publisher = true
		route = "ads/" + strings.TrimPrefix(route, "publisher/")
	} else if strings.HasPrefix(route, "sync") && f.Scope == "publisher" {
		f.publisher = true
		f.Scope = "ads"
	} else if route == "insights" {
		// 综合洞察只使用自营收益，防止同一广告被重复计算。
		f.publisher = true
	}
	if err := f.validate(route); err != nil {
		return Result{}, err
	}
	scoped := f.AllowedAppIDs != nil
	if scoped && route == "sync" {
		return Result{}, tenant.ErrForbidden
	}
	rows, err := s.Store.Accounts(ctx, f)
	if scoped && errors.Is(err, tenant.ErrNotFound) {
		return Result{}, tenant.ErrForbidden
	}
	if err != nil {
		return Result{}, err
	}
	accounts := slices.DeleteFunc(rows, func(a Account) bool { return !f.visible(a, route) })
	if scoped {
		allowed := make(map[string]bool, len(f.AllowedAppIDs))
		for _, id := range f.AllowedAppIDs {
			allowed[id] = true
		}
		accounts = slices.DeleteFunc(accounts, func(a Account) bool {
			if !allowed[a.AppID] || f.AppID != "" && f.AppID != a.AppID {
				return true
			}
			delete(allowed, a.AppID)
			return false
		})
	}
	if len(accounts) == 0 && f.AppID != "" {
		return Result{}, tenant.ErrForbidden
	}
	if route == "sync" {
		if !f.Owner {
			return Result{}, tenant.ErrForbidden
		}
		return s.start(ctx, f, accounts)
	}

	kinds := f.kinds(route)
	begin := f.date(1 - 2*f.Days)
	if strings.HasPrefix(route, "ads/settlements") {
		begin = f.date(-f.Days - 15)
	}
	read := s.Store.Read
	readKinds := slices.Clone(kinds)
	status := strings.HasPrefix(route, "sync/")
	if status {
		read = s.Store.ReadStatus
		if f.Scope == "ads" {
			readKinds = append(readKinds, "units", "settlements")
			if f.publisher {
				readKinds = append(readKinds, "inventory")
			}
		}
	}
	if route == "ads/inventory" || scoped && route == "portrait" {
		begin = f.End
	}
	if f.publisher {
		for i, k := range readKinds {
			if adKind(k) {
				readKinds[i] = "publisher_" + k
			}
		}
	}
	if len(accounts) > 0 {
		if err := read(ctx, accounts, readKinds, begin, f.End); err != nil {
			return Result{}, err
		}
	}
	targetTotal := len(accounts)
	details := route == "sync/accounts"
	for i := range accounts {
		a := &accounts[i]
		a.publisher = f.publisher
		a.Days = slices.Clone(a.Days)
		if scoped {
			a.Days = slices.DeleteFunc(a.Days, func(d Day) bool {
				return !slices.Contains(readKinds, d.Kind) || d.Date < begin || d.Date > f.End || !a.permits(d.Kind)
			})
			for j, d := range a.Days {
				a.Days[j].Message = safeIssue(d)
			}
		}
		if f.publisher {
			for j := range a.Days {
				a.Days[j].Kind = strings.TrimPrefix(a.Days[j].Kind, "publisher_")
			}
		}
		if !details {
			a.excludeDenied(scoped && status)
		}
	}
	if !details {
		accounts = slices.DeleteFunc(accounts, func(a Account) bool {
			if scoped && route == "ads/efficiency" {
				return !a.permits("ads") || !a.permits("mp")
			}
			if strings.HasPrefix(route, "ads/") {
				return !a.permits(kinds[0])
			}
			return !slices.ContainsFunc(kinds, a.permits)
		})
		if len(accounts) == 0 && !status {
			if scoped && f.AppID != "" {
				return Result{}, tenant.ErrForbidden
			}
			if scoped && (f.Source != "" || f.Slot != "" || f.ID != "") {
				return Result{}, ErrInput
			}
			return Result{State: "empty", End: f.End, Items: []Item{}}, nil
		}
	}
	if status {
		r, err := s.status(ctx, f, accounts, kinds, details)
		if scoped {
			r.TargetTotal = targetTotal
		}
		return r, err
	}

	if scoped && (route == "sources/trend" || route == "sources/accounts") {
		rows := sources(f, "sources/comparison", accounts).Items
		if !slices.ContainsFunc(rows, func(i Item) bool { return i.ID == f.Source }) {
			return Result{}, ErrInput
		}
	}
	result := report(f, route, accounts)
	if scoped {
		compactSamples(result.Samples)
		for _, item := range result.Items {
			compactSamples(item.Samples)
		}
		if f.Slot != "" && result.Total == 0 || result.missingTarget {
			return Result{}, ErrInput
		}
		for _, a := range accounts {
			for _, d := range a.Days {
				if !d.Updated.IsZero() && d.Updated.Format(time.RFC3339) > result.UpdatedAt {
					result.UpdatedAt = d.Updated.Format(time.RFC3339)
				}
			}
		}
	}
	if len(accounts) == 1 && (result.State == "empty" || result.State == "partial" || result.State == "delayed") {
		for _, d := range accounts[0].Days {
			if d.Date != f.End || d.Message == "" {
				continue
			}
			result.Message = issueMessage(d)
			if result.State == "empty" && d.State != "ok" {
				result.State = d.State
			}
			if d.State == "blocked" && len(kinds) == 1 && strings.HasPrefix(route, "ads/settlement-totals/") {
				result.State = "blocked"
			}
			break
		}
	}
	return result, nil
}

// 只忽略该类数据最新一次明确的拒绝。空结果、缺日及暂时错误仍按原口径展示。
func (a *Account) excludeDenied(keepAuxiliary bool) {
	latest := map[string]Day{}
	for _, d := range a.Days {
		if d.Date > latest[d.Kind].Date {
			latest[d.Kind] = d
		}
	}
	for k, d := range latest {
		if keepAuxiliary && adKind(k) && k != "ads" {
			continue
		}
		if d.State == "blocked" || d.Attempt == "blocked" {
			if a.denied == nil {
				a.denied = map[string]bool{}
			}
			a.denied[k] = true
		}
	}
	a.Days = slices.DeleteFunc(a.Days, func(d Day) bool { return !a.permits(d.Kind) })
}

// MCP 不回传历史快照中的错误原文。
func safeIssue(d Day) string {
	if d.Message == "小程序尚未完成流量主签约" || d.Message == "未完成服务商代运营签约（微信 1735）" {
		return issueMessage(d)
	}
	state := d.Attempt
	if state == "" {
		state = d.State
	}
	switch state {
	case "error":
		return "微信统计查询失败"
	case "delayed":
		return "微信统计暂未就绪"
	case "blocked":
		return "微信统计接口拒绝访问"
	}
	return ""
}
func issueMessage(d Day) string {
	if d.Message == "小程序尚未完成流量主签约" {
		return "未完成服务商代运营签约（微信 1735）"
	}
	if d.Message != "" {
		return d.Message
	}
	if d.State == "blocked" {
		return "微信接口未获授权"
	}
	return "微信统计暂不可用"
}

func (s *Service) status(ctx context.Context, f Filter, accounts []Account, kinds []string, details bool) (Result, error) {
	r := newResult(f)
	r.Total = len(accounts)
	for idx, a := range accounts {
		row := accountRow(a)
		row.Kind = "mp"
		if a.Type == 1 {
			row.Kind = "oa"
		}
		expected, complete, empty := 0, 0, 0
		labeled := details && f.AllowedAppIDs != nil
		checked := map[string]int{}
		issues := map[string]Day{}
		for _, k := range kinds {
			if a.permits(k) {
				expected += 2 * f.Days
			}
		}
		var issue Day
		var auxiliary string
		for _, d := range a.Days {
			if !a.permits(d.Kind) {
				continue
			}
			if f.Scope == "ads" && d.Date == f.End && (d.Kind == "units" || d.Kind == "settlements" || d.Kind == "inventory") {
				attempt := d.Attempt
				if attempt == "" {
					attempt = d.State
				}
				if attempt == "error" || attempt == "blocked" || attempt == "delayed" {
					label := "广告单元"
					if d.Kind == "inventory" {
						label = "广告位清单"
					}
					if d.Kind == "settlements" {
						label = "结算记录"
					}
					auxiliary = label + " · " + issueMessage(d)
					if labeled {
						row.Labels[d.Kind] = attempt
					}
				}
				continue
			}
			if !slices.Contains(kinds, d.Kind) {
				continue
			}
			if !d.Updated.IsZero() && d.Updated.Format(time.RFC3339) > r.UpdatedAt {
				r.UpdatedAt = d.Updated.Format(time.RFC3339)
			}
			if d.confirmedEmpty() {
				if labeled {
					checked[d.Kind]++
				}
				empty++
				continue
			}
			if d.State == "ok" && !d.stale() && hasCoreMetrics(d) {
				if labeled {
					checked[d.Kind]++
				}
				complete++
				continue
			}
			if d.Attempt != "" {
				d.State = d.Attempt
			}
			if d.State == "error" || d.State == "blocked" || d.State == "delayed" {
				if labeled && d.Date > issues[d.Kind].Date {
					issues[d.Kind] = d
				}
				if d.Date > issue.Date || d.Date == issue.Date && d.State == "error" {
					issue = d
				}
			}
		}
		if labeled {
			for _, k := range kinds {
				switch {
				case !a.permits(k):
					row.Labels[k] = "unauthorized"
				case issues[k].State != "":
					row.Labels[k] = issues[k].State
				case checked[k] == 0:
					row.Labels[k] = "empty"
				case checked[k] < 2*f.Days:
					row.Labels[k] = "partial"
				default:
					row.Labels[k] = "ok"
				}
			}
		}
		switch {
		case expected == 0:
			row.State, row.Message = "blocked", a.blockedReason(f.Scope)
		case complete == expected:
			row.State = "ok"
		case issue.Date != "":
			row.State, row.Message = issue.State, issueMessage(issue)
			if issue.State != "blocked" {
				label := map[string]string{"mp": "访问趋势", "sources": "访问来源", "oa": "内容统计", "fans": "关注统计", "ads": "广告日报"}[issue.Kind]
				row.Message = issue.Date + " " + label + " · " + row.Message
			}
		case complete+empty == expected:
			row.State, row.Message = "ok", fmt.Sprintf("已查询 %d 项，%d 项无记录", expected, empty)
			if f.Scope != "ads" {
				row.Message += "按 0 统计"
			}
		case complete == 0 && empty == 0:
			row.State, row.Message = "empty", "等待微信统计"
		default:
			row.State, row.Message = "partial", fmt.Sprintf("已查询 %d/%d 项日统计，%d 项无记录", complete+empty, expected, empty)
		}
		var running bool
		if f.AllowedAppIDs == nil {
			var err error
			_, running, err = s.Cache.Get(ctx, lockKey(a))
			if err != nil {
				return r, err
			}
		}
		if running {
			row.State = "running"
			r.Running = true
			row.Message = "正在同步"
		}
		if !running && expected > 0 && complete+empty == expected {
			r.Queried++
		}
		if row.State == "ok" {
			if empty == 0 {
				r.Covered++
			}
			if auxiliary != "" {
				row.State, row.Message = "partial", auxiliary
			}
		}
		if row.State == "blocked" {
			r.Blocked++
		}
		if row.State != "ok" {
			r.State = "partial"
		}
		if details && len(r.Items) < f.Limit && idx >= (f.Page-1)*f.Limit {
			r.Items = append(r.Items, row)
		}
	}
	if r.Total == 0 {
		r.State = "empty"
	} else if r.State == "partial" {
		if r.Blocked > 0 {
			r.Message = fmt.Sprintf("%d 个账号暂不可用，原因见账号列表", r.Blocked)
		} else {
			r.Message = "部分统计待补齐，原因见账号列表"
		}
	}
	return r, nil
}

func hasCoreMetrics(d Day) bool {
	var keys []string
	switch d.Kind {
	case "mp":
		keys = []string{"mp_visit_uv_daily_avg", "mp_visit_pv", "mp_visit_uv_new", "mp_session_cnt"}
	case "sources":
		return len(d.Groups["sources"]) > 0
	case "oa":
		keys = []string{"oa_read_daily_avg", "oa_share_daily_avg"}
	case "fans":
		keys = []string{"oa_new_user", "oa_cancel_user"}
	case "ads":
		keys = []string{"income"}
	default:
		return false
	}
	for _, k := range keys {
		if _, ok := d.Values[k]; !ok {
			return false
		}
	}
	return true
}
