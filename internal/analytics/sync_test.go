package analytics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestSyncWindows(t *testing.T) {
	f := Filter{End: "2026-12-28"}
	if got := windows(f, "mp", nil, false); len(got) != 60 || got[0].end != "2026-12-28" || got[59].begin != "2026-10-30" {
		t.Fatalf("first binding: %+v", got)
	}
	var days []Day
	for i := range 60 {
		days = append(days, Day{Kind: "mp", Date: f.date(-i), State: "ok"})
	}
	days[5].State = "delayed"
	if got := windows(f, "mp", days, false); len(got) != 1 || got[0].begin != "2026-12-23" {
		t.Fatal(got)
	}
	days[5] = Day{Kind: "mp", Date: f.date(-5), State: "empty", Attempt: "empty"}
	days[1] = Day{Kind: "mp", Date: f.date(-1), State: "empty", Attempt: "empty"}
	days[9] = Day{Kind: "mp", Date: f.date(-9), State: "empty", Attempt: "error"}
	if got := windows(f, "mp", days, false); len(got) != 2 || got[0].end != f.date(-1) || got[1].end != f.date(-9) {
		t.Fatalf("only revisit recent empty and failed dates: %+v", got)
	}
	if len(windows(f, "mp", days, true)) != 60 {
		t.Fatal("new authorization requires backfill")
	}
	if len(windows(f, "portrait", nil, true)) != 1 {
		t.Fatal("portrait only accepts yesterday")
	}
}

type fakeStore struct {
	accounts []Account
	Store
	read       []string
	begin, end string
	saved      []Day
}

func (s *fakeStore) Accounts(context.Context, Filter) ([]Account, error) {
	return append([]Account{}, s.accounts...), nil
}
func (s *fakeStore) Read(_ context.Context, _ []Account, kinds []string, begin, end string) error {
	s.begin, s.end = begin, end
	s.read = kinds
	return nil
}
func (s *fakeStore) Save(_ context.Context, _ Account, d Day) error {
	s.saved = append(s.saved, d)
	return nil
}
func TestScopeRead(t *testing.T) {
	store := &fakeStore{accounts: []Account{{Type: 2, AppID: "wx", Binding: "1", FuncIDs: []int{18, 135}, Authorized: time.Now()}}}
	s := Service{Store: store}
	f := Filter{AppID: "wx", Access: Access{Ads: true}}
	if _, err := s.Query(t.Context(), f, "ads/insights"); err != nil || len(store.read) != 1 || store.read[0] != "ads" {
		t.Fatal(err, store.read)
	}
	if _, err := s.Query(t.Context(), f, "ads/efficiency"); err == nil {
		t.Fatal("linked data without access")
	}
	f.Metric = "mp_visit_pv"
	if _, err := s.Query(t.Context(), f, "ads/trend"); err == nil {
		t.Fatal("wrong kind")
	}
}

func (s *fakeStore) ReadStatus(ctx context.Context, a []Account, kinds []string, begin, end string) error {
	return s.Read(ctx, a, kinds, begin, end)
}

type testTokens struct{}

func (testTokens) Token(context.Context, string) (string, error) { return "test", nil }

func TestCollectMarksMissingAdDaysAfterReauthorization(t *testing.T) {
	f := Filter{Days: 7, End: "2020-03-11"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Query().Get("action") {
		case "publisher_adpos_general", "publisher_adunit_general", "get_adunit_list", "publisher_settlement":
			_, _ = io.WriteString(w, `{"total_num":0,"list":[]}`)
		case "agency_get_adpos_genenral":
			_, _ = io.WriteString(w, `{"total_num":1,"list":[{"date":"2020-03-11","ad_slot":"banner","publisher_income":0}]}`)
		case "agency_get_adunit_general":
			_, _ = io.WriteString(w, `{"total_num":0,"list":[]}`)
		case "agency_get_settlement":
			_, _ = io.WriteString(w, `{"total_num":0,"settlement_list":[]}`)
		}
	}))
	defer server.Close()
	a := Account{AppID: "wx", Type: 2, FuncIDs: []int{135}, Authorized: time.Now()}
	for _, kind := range []string{"ads", "units", "settlements"} {
		a.Days = append(a.Days, Day{Date: "2020-03-09", Kind: kind, State: "ok"})
	}
	store := &fakeStore{}
	s := Service{Store: store, Tokens: testTokens{}, Client: wxopen.NewClient(wxopen.WithBaseURL(server.URL))}
	if err := s.collect(t.Context(), a, f, true, false, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.read, []string{"publisher_ads", "publisher_units", "ads", "units"}) || store.begin != f.date(-59) || store.end != f.End {
		t.Fatalf("previous range not checked: %+v", store)
	}
	var missing []string
	var zeroIncome, emptyUnits bool
	for _, d := range store.saved {
		if d.Date == f.End {
			if value, ok := d.Values["income"]; ok && d.Kind == "ads" && d.State == "ok" && value == 0 {
				zeroIncome = true
			}
			if d.Kind == "units" && d.State == "empty" {
				emptyUnits = true
			}
		}
		if d.Kind == "settlements" {
			t.Fatal("fabricated settlement", d)
		}
		if !strings.HasPrefix(d.Kind, "publisher_") && d.Date == "2020-03-09" && d.State == "empty" && d.Values == nil && d.Groups == nil {
			missing = append(missing, d.Kind)
		}
	}
	if !zeroIncome || !emptyUnits || !slices.Equal(missing, []string{"ads", "units"}) {
		t.Fatalf("missing attempts: %+v", store.saved)
	}
}

func TestSyncAccountReasons(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{MP: true, OA: true, Ads: true}}
	accounts := []Account{
		{AppID: "a", Type: 1, Name: "未认证账号", FuncIDs: []int{2, 7}},
		{AppID: "b", Type: 2, Name: "未授权账号"},
		{AppID: "c", Type: 2, Name: "未签约账号", FuncIDs: []int{18, 135}, Days: []Day{{Kind: "ads", Date: f.End, State: "blocked", Message: "小程序尚未完成流量主签约"}}},
	}
	svc := Service{Store: &fakeStore{accounts: accounts}, Cache: cache.NewLocal()}
	r, err := svc.Query(t.Context(), f, "sync/accounts")
	if err != nil || len(r.Items) != 3 || r.Blocked != 2 || r.Message == r.Items[0].Message || !strings.Contains(r.Items[0].Message, "未认证") || !strings.Contains(r.Items[1].Message, "18") {
		t.Fatalf("%+v %v", r, err)
	}
	f.Scope = "ads"
	r, err = svc.Query(t.Context(), f, "sync/accounts")
	if err != nil || len(r.Items) != 2 || !strings.Contains(r.Items[1].Message, "代运营签约") || r.Items[1].State != "blocked" {
		t.Fatalf("%+v %v", r, err)
	}
	status, err := svc.Query(t.Context(), f, "sync/status")
	if err != nil || status.State != "empty" || status.Total != 0 || status.Message != "" {
		t.Fatalf("summary %+v %v", status, err)
	}
}

func TestSyncStatusEmptyDistinctFromMissing(t *testing.T) {
	f := Filter{End: "2026-12-28", Days: 7, Access: Access{OA: true}}
	a := Account{Type: 1, Verified: true, FuncIDs: []int{2, 7}}
	for i := range 14 {
		a.Days = append(a.Days, Day{Date: f.date(-i), Kind: "oa", State: "ok", Values: map[string]float64{"oa_read_daily_avg": 1, "oa_share_daily_avg": 0}}, Day{Date: f.date(-i), Kind: "fans", State: "empty", Attempt: "empty"})
	}
	s := Service{Store: &fakeStore{accounts: []Account{a}}, Cache: cache.NewLocal()}
	r, err := s.Query(t.Context(), f, "sync/accounts")
	if err != nil || r.State != "ok" || r.Items[0].State != "ok" || r.Queried != 1 || !strings.Contains(r.Items[0].Message, "14 项无记录") {
		t.Fatalf("%+v %v", r, err)
	}
	a.Days[3].State = "delayed"
	a.Days[3].Attempt = "delayed"
	a.Days[3].Message = "微信系统繁忙（微信 61504）"
	r, err = s.Query(t.Context(), f, "sync/accounts")
	if err != nil || r.Queried != 0 || !strings.Contains(r.Items[0].Message, "61504") {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestSyncStatusRequiresCompletePermittedPeriods(t *testing.T) {
	f := Filter{Days: 7, End: "2020-03-11", Access: Access{MP: true, OA: true, Ads: true}}
	check := func(a Account, want string) {
		t.Helper()
		store := &fakeStore{accounts: []Account{a}}
		s := Service{Store: store, Cache: cache.NewLocal()}
		for _, route := range []string{"sync/status", "sync/accounts"} {
			r, err := s.Query(t.Context(), f, route)
			if route == "sync/status" && want == "blocked" {
				if err != nil || r.State != "empty" || r.Total != 0 {
					t.Fatal(r, err)
				}
				continue
			}
			if err != nil || store.begin != f.date(-13) || store.end != f.End || (r.Covered == 1) != (want == "ok") || (r.State == "ok") != (want == "ok") || want != "ok" && r.Message == "" {
				t.Fatalf("%s want %s, read %s to %s: %+v, %v", route, want, store.begin, store.end, r, err)
			}
			if route == "sync/accounts" && (len(r.Items) != 1 || r.Items[0].State != want || want != "ok" && r.Items[0].Message == "") {
				t.Fatalf("want %s: %+v", want, r.Items)
			}
		}
	}
	mp := Account{Type: 2, AppID: "wx", FuncIDs: []int{18, 135}}
	oa := Account{Type: 1, AppID: "oa", FuncIDs: []int{7}, Verified: true}
	for i := range 14 {
		mp.Days = append(mp.Days, Day{Kind: "mp", Date: f.date(-i), State: "ok", Values: map[string]float64{"mp_visit_pv": 0, "mp_session_cnt": 0, "mp_visit_uv_daily_avg": 0, "mp_visit_uv_new": 0}},
			Day{Kind: "sources", Date: f.date(-i), State: "ok", Groups: map[string][]Item{"sources": {{ID: "1", Values: map[string]float64{"count": 0}}}}})
		oa.Days = append(oa.Days, Day{Kind: "oa", Date: f.date(-i), State: "ok", Values: map[string]float64{"oa_read_daily_avg": 0, "oa_share_daily_avg": 0}})
	}
	check(mp, "ok")
	mp.Days[27].Attempt = "empty"
	check(mp, "partial")
	mp.Days = mp.Days[:27]
	check(mp, "partial")
	check(oa, "ok")
	oa.FuncIDs = []int{7, 2}
	check(oa, "partial")
	for i := range 14 {
		oa.Days = append(oa.Days, Day{Kind: "fans", Date: f.date(-i), State: "ok", Values: map[string]float64{"oa_new_user": 0, "oa_cancel_user": 0}})
	}
	check(oa, "ok")
	f.Scope = "ads"
	mp.Days = []Day{{Kind: "settlements", Date: f.End, State: "ok", Values: map[string]float64{"revenue": 500}}}
	check(mp, "empty")
	for i := range 14 {
		mp.Days = append(mp.Days, Day{Kind: "ads", Date: f.date(-i), State: "ok", Values: map[string]float64{"income": 0}})
	}
	check(mp, "ok")
	for _, kind := range []string{"units", "settlements"} {
		mp.Days[0] = Day{Kind: kind, Date: f.End, State: "error", Message: "明细拉取失败"}
		store := &fakeStore{accounts: []Account{mp}}
		svc := Service{Store: store, Cache: cache.NewLocal()}
		result, err := svc.Query(t.Context(), f, "sync/accounts")
		if err != nil || result.State != "partial" || result.Covered != 1 || len(result.Items) != 1 || result.Items[0].State != "partial" || result.Items[0].Message == "" {
			t.Fatalf("辅助数据失败应保留日报覆盖并显示提示: %s %+v %v", kind, result, err)
		}
	}
	mp.Days[0] = Day{}
	delete(mp.Days[14].Values, "income")
	check(mp, "partial")
	mp.Days[1].Attempt = "blocked"
	mp.Days[1].Message = "流量主未开通"
	check(mp, "blocked")
	mp.Days[1].Attempt = "error"
	mp.Days[1].Message = "微信统计拉取失败"
	check(mp, "error")
}
