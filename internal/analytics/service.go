package analytics

import (
	"context"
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
	if err := f.validate(route); err != nil {
		return Result{}, err
	}
	rows, err := s.Store.Accounts(ctx, f)
	if err != nil {
		return Result{}, err
	}
	accounts := slices.DeleteFunc(rows, func(a Account) bool { return !f.visible(a, route) })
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
	if strings.HasPrefix(route, "sync/") {
		readKinds := kinds
		if f.Scope == "ads" {
			readKinds = []string{"ads", "units", "settlements"}
		}
		if err := s.Store.ReadStatus(ctx, accounts, readKinds, begin, f.End); err != nil {
			return Result{}, err
		}
		return s.status(ctx, f, accounts, kinds, route == "sync/accounts")
	}
	if err := s.Store.Read(ctx, accounts, kinds, begin, f.End); err != nil {
		return Result{}, err
	}
	result := report(f, route, accounts)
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
		expected, complete := 0, 0
		for _, k := range kinds {
			if a.permits(k) {
				expected += 2 * f.Days
			}
		}
		var issue Day
		var auxiliary string
		for _, d := range a.Days {
			if f.Scope == "ads" && d.Date == f.End && (d.Kind == "units" || d.Kind == "settlements") {
				attempt := d.Attempt
				if attempt == "" {
					attempt = d.State
				}
				if attempt == "error" || attempt == "blocked" || attempt == "delayed" {
					label := "广告单元"
					if d.Kind == "settlements" {
						label = "结算记录"
					}
					auxiliary = label + " · " + issueMessage(d)
				}
				continue
			}
			if !slices.Contains(kinds, d.Kind) || !a.permits(d.Kind) {
				continue
			}
			if !d.Updated.IsZero() && d.Updated.Format(time.RFC3339) > r.UpdatedAt {
				r.UpdatedAt = d.Updated.Format(time.RFC3339)
			}
			if d.State == "ok" && !d.stale() && hasCoreMetrics(d) {
				complete++
				continue
			}
			if d.Attempt != "" {
				d.State = d.Attempt
			}
			if (d.State == "error" || d.State == "blocked" || d.State == "delayed") && (d.Date > issue.Date || d.Date == issue.Date && d.State == "error") {
				issue = d
			}
		}
		switch {
		case expected == 0:
			row.State, row.Message = "blocked", a.blockedReason(f.Scope)
		case complete == expected:
			row.State = "ok"
		case issue.State == "blocked" || issue.Date == f.End || complete == 0 && issue.Date != "":
			row.State, row.Message = issue.State, issueMessage(issue)
			if issue.State != "blocked" {
				label := map[string]string{"mp": "访问趋势", "sources": "访问来源", "oa": "内容统计", "fans": "关注统计", "ads": "广告日报"}[issue.Kind]
				row.Message = issue.Date + " " + label + " · " + row.Message
			}
		case complete == 0:
			row.State, row.Message = "empty", "等待微信统计"
		default:
			row.State, row.Message = "partial", fmt.Sprintf("本期及上期已有 %d/%d 项日统计", complete, expected)
		}
		_, running, err := s.Cache.Get(ctx, lockKey(a))
		if err != nil {
			return r, err
		}
		if running {
			row.State = "running"
			r.Running = true
			row.Message = "正在同步"
		}
		if row.State == "ok" {
			r.Covered++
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
			r.Message = "部分统计未齐，原因见账号列表"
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
