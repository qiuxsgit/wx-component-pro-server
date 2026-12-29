package analytics

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type window struct{ begin, end string }

func windows(f Filter, kind string, days []Day, full bool) []window {
	switch kind {
	case "ads", "units", "settlements", "publisher_ads", "publisher_units", "publisher_settlements":
		return []window{{f.date(-59), f.End}}
	case "portrait", "publisher_inventory":
		return []window{{f.End, f.End}}
	case "oa":
		n := 60
		var spans []window
		for i := 0; i < n; i += 7 {
			spans = append(spans, window{f.date(-min(i+6, n-1)), f.date(-i)})
		}
		return spans
	}
	have := map[string]bool{}
	for _, d := range days {
		if d.Kind == kind && (d.State == "ok" && !d.stale() || d.State == "empty" && d.Date < f.date(-2)) {
			have[d.Date] = true
		}
	}
	var spans []window
	for i := range 60 {
		date := f.date(-i)
		maturing := kind == "retention" && (i <= 7 || i == 14 || i == 30)
		if !full && have[date] && !maturing {
			continue
		}
		spans = append(spans, window{date, date})
	}
	return spans
}
func (d Day) stale() bool { return d.Attempt != "" && d.Attempt != "ok" }

// Unchanged OA days use the existing OA scheduler's cache. Fill new days,
// failed dates and explicit gaps without replaying two months on every retry.
func oaRefresh(a Account, span window, days []Day, full bool) bool {
	if full {
		return true
	}
	expected := 0
	for _, kind := range []string{"oa", "fans", "articles"} {
		if a.permits(kind) {
			expected++
		}
	}
	start, _ := time.Parse(time.DateOnly, span.begin)
	stop, _ := time.Parse(time.DateOnly, span.end)
	expected *= int(stop.Sub(start)/(24*time.Hour)) + 1
	for _, d := range days {
		if d.Date < span.begin || d.Date > span.end {
			continue
		}
		if d.State == "empty" {
			expected--
			continue
		}
		if d.State != "ok" || d.stale() {
			return true
		}
		expected--
	}
	return expected > 0
}

func lockKey(a Account) string {
	return fmt.Sprintf("wxcp:analytics:%d:%s:%s", a.TenantID, a.AppID, a.Binding)
}
func (s *Service) claim(ctx context.Context, a Account) (func(), bool, error) {
	key := lockKey(a)
	token := strconv.FormatInt(time.Now().UnixNano(), 10)
	ok, err := s.Cache.SetNX(ctx, key, token, 16*time.Minute)
	return func() {
		release, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if e := s.Cache.ReleaseLock(release, key, token); e != nil {
			slog.Warn("analytics release lock failed", "error", e)
		}
	}, ok, err
}

func (s *Service) start(ctx context.Context, f Filter, accounts []Account) (Result, error) {
	r := newResult(f)
	for _, a := range accounts {
		unlock, ok, err := s.claim(ctx, a)
		if err != nil {
			return r, err
		}
		r.Running = true
		if ok {
			go s.syncAccount(context.WithoutCancel(ctx), a, true, unlock)
		}
	}
	if !r.Running {
		r.State = "empty"
		r.Message = "当前范围没有可同步的账号"
	}
	return r, nil
}

// Run checks for new authorizations throughout the day and refreshes yesterday after 08:00 CST.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		if err := s.sweep(ctx); err != nil && ctx.Err() == nil {
			slog.Error("analytics sweep", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (s *Service) sweep(ctx context.Context) error {
	accounts, err := s.Store.Accounts(ctx, Filter{})
	if err != nil {
		return err
	}
	for _, a := range accounts {
		now := time.Now().In(zone)
		last, _, err := s.Cache.Get(ctx, lockKey(a)+":done")
		if err != nil {
			return err
		}
		if raw, ok := strings.CutPrefix(last, retryPrefix(a)); ok {
			retry, parseErr := strconv.ParseInt(raw, 10, 64)
			if parseErr == nil && now.Unix() < retry {
				continue
			}
		}
		if last == checkpoint(a, now) || now.Hour() < 8 && last != "" && last == checkpoint(a, now.AddDate(0, 0, -1)) {
			continue
		}
		unlock, ok, err := s.claim(ctx, a)
		if err != nil {
			return err
		}
		if ok {
			s.syncAccount(ctx, a, false, unlock)
		}
	}
	return nil
}
func retryPrefix(a Account) string {
	// 旧重试记录未保留错误码。仅让待重试账号在升级后重新分类一次，保留正常账号和已完成日期的进度。
	return strconv.FormatInt(a.Authorized.UnixMicro(), 10) + "/retry-v2/"
}
func checkpoint(a Account, now time.Time) string {
	return fmt.Sprintf("%d/%s", a.Authorized.UnixMicro(), now.Format(time.DateOnly))
}

func (s *Service) syncAccount(parent context.Context, a Account, manual bool, unlock func()) {
	defer unlock()
	ctx, cancel := context.WithTimeout(parent, 15*time.Minute)
	defer cancel()
	now := time.Now().In(zone)
	f := Filter{TenantID: a.TenantID, End: now.AddDate(0, 0, -1).Format(time.DateOnly)}
	key := lockKey(a) + ":done"
	last, _, err := s.Cache.Get(ctx, key)
	if err != nil {
		return
	}
	full := !strings.HasPrefix(last, strconv.FormatInt(a.Authorized.UnixMicro(), 10)+"/")
	if now.Hour() < 8 && !manual && !full {
		return
	}
	if !manual && !full && last == checkpoint(a, now) {
		return
	}
	err = s.collect(ctx, a, f, full, manual)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("analytics sync incomplete", "tenant_id", a.TenantID, "error", err)
			if e := s.Cache.Set(ctx, key, retryPrefix(a)+strconv.FormatInt(now.Add(time.Hour).Unix(), 10), 72*time.Hour); e != nil {
				slog.Warn("analytics retry", "error", e)
			}
		}
		return
	}
	if now.Hour() < 8 {
		now = now.AddDate(0, 0, -1)
	}
	if err = s.Cache.Set(ctx, key, checkpoint(a, now), 72*time.Hour); err != nil {
		slog.Warn("analytics checkpoint", "error", err)
	}
}
func (s *Service) collect(ctx context.Context, a Account, f Filter, full, manual bool) error {
	kinds := []string{"mp", "sources", "pages", "retention", "portrait", "publisher_ads", "publisher_units", "publisher_inventory", "publisher_settlements", "ads", "units", "settlements"}
	if a.Type == 1 {
		kinds = []string{"oa"}
	}
	list := []Account{a}
	if !full {
		readKinds := []string{"mp", "sources", "pages", "retention"}
		if a.Type == 1 {
			readKinds = []string{"oa", "fans", "articles"}
		}
		if err := s.Store.Read(ctx, list, readKinds, f.date(-59), f.End); err != nil {
			return err
		}
	}
	// 续跑时只跳过本次授权后已完成的日期，避免旧授权的快照掩盖未完成的回补。
	var current []Day
	for _, d := range list[0].Days {
		if !d.AttemptedAt.Before(a.Authorized) {
			current = append(current, d)
		}
	}
	if a.Type == 2 {
		// 即使重新授权，也要核对同一归属下旧日报是否仍在微信本次返回的范围中。
		previous := []string{"publisher_ads", "publisher_units"}
		if a.permits("ads") {
			previous = append(previous, "ads", "units")
		}
		if err := s.Store.ReadStatus(ctx, list, previous, f.date(-59), f.End); err != nil {
			return err
		}
	}
	var token string
	var tokenErr error
	if a.Type == 2 {
		token, tokenErr = s.Tokens.Token(ctx, a.AppID)
	}
	var incomplete bool
	for _, kind := range kinds {
		if !a.permits(kind) && (kind != "oa" || !a.permits("fans")) {
			continue
		}
		spans := windows(f, kind, current, full)
		if manual && kind != "oa" && kind != "portrait" && (len(spans) == 0 || spans[0].end < f.End) {
			spans = append([]window{{f.End, f.End}}, spans...)
		}
		for _, span := range spans {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var rows []Day
			err := tokenErr
			if kind == "oa" {
				if s.OA == nil {
					return errors.New("未接入公众号服务")
				}
				var resp struct {
					Days []Day `json:"days"`
				}
				err = s.OA.Analytics(ctx, map[string]any{"tenant_id": strconv.FormatInt(a.TenantID, 10), "appid": a.AppID, "ownership_binding": a.Binding, "begin": span.begin, "end": span.end, "refresh": oaRefresh(a, span, current, full || manual && span.end == f.End)}, &resp)
				rows = resp.Days
			} else if err == nil {
				rows, err = FetchWeChat(ctx, s.Client, token, kind, span.begin, span.end)
			}
			if err != nil {
				state, msg := WeChatIssue(err)
				if kind == "oa" {
					var response *oaclient.AnalyticsError
					switch {
					case errors.As(err, &response) && response.Status == 409:
						state, msg = "delayed", "公众号统计正在同步，请稍后查看"
					case errors.As(err, &response):
						msg = response.Error()
					case errors.Is(err, context.DeadlineExceeded):
						msg = "公众号统计请求超时"
					default:
						msg = "公众号统计连接或响应异常"
					}
				} else if tokenErr != nil && state == "error" {
					msg = "获取授权方凭证时" + msg
				}
				failed := []string{kind}
				if kind == "oa" {
					failed = []string{"oa", "articles", "fans"}
				}
				for _, k := range failed {
					if a.permits(k) {
						if e := s.Store.Save(ctx, a, Day{Kind: k, Date: span.end, State: state, Message: msg}); e != nil {
							return e
						}
					}
				}
				incomplete = incomplete || state != "blocked"
				break
			}
			base, own := strings.CutPrefix(kind, "publisher_")
			if len(rows) == 0 && base != "settlements" {
				rows = []Day{{Date: span.end, Kind: kind, State: "empty"}}
			}
			if base == "ads" || base == "units" {
				present := make(map[string]bool, len(rows))
				for _, d := range rows {
					present[d.Date] = true
				}
				// 分页完整返回时，空白日期表示微信未列出广告记录，区别于接口异常。
				if own && base == "ads" {
					for _, old := range list[0].Days {
						if old.Kind == kind && old.Attempt == "empty" {
							present[old.Date] = true
						}
					}
					for date := range 60 {
						day := f.date(-date)
						if !present[day] {
							rows = append(rows, Day{Date: day, Kind: kind, State: "empty"})
							present[day] = true
						}
					}
				}
				for _, old := range list[0].Days {
					if old.Kind == kind && !present[old.Date] && old.Attempt != "empty" {
						rows = append(rows, Day{Date: old.Date, Kind: kind, State: "empty"})
					}
				}
			}
			for _, d := range rows {
				if !a.permits(d.Kind) {
					continue
				}
				if d.WeChatCode != 0 {
					d.State, d.Message = WeChatIssue(&wxopen.APIError{ErrCode: d.WeChatCode})
				}
				if d.State == "error" || d.State == "delayed" {
					incomplete = true
					if d.Message == "" {
						d.Message = "微信统计不完整，等待补齐"
					}
				}
				if !own && d.State == "empty" && d.Date == f.End && kind != "ads" && kind != "units" && d.Kind != "articles" && d.Kind != "portrait" && d.Kind != "retention" {
					incomplete = true
				}
				if err := s.Store.Save(ctx, a, d); err != nil {
					return err
				}
			}
		}
	}
	if incomplete {
		return errors.New("部分统计等待补齐")
	}
	return nil
}
