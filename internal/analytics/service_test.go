package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

type scopedStore struct {
	fakeStore
	readIDs []string
}

func (s *scopedStore) Read(ctx context.Context, accounts []Account, kinds []string, begin, end string) error {
	for _, a := range accounts {
		s.readIDs = append(s.readIDs, a.AppID)
	}
	return s.fakeStore.Read(ctx, accounts, kinds, begin, end)
}

func TestScopedReadBeforeAggregation(t *testing.T) {
	f := Filter{Access: Access{MP: true}, Kind: "mp", End: "2026-12-28", Days: 7, AllowedAppIDs: []string{}}
	a, b := testAccount(f), testAccount(f)
	b.AppID = "other"
	store := &scopedStore{fakeStore: fakeStore{accounts: []Account{a, b, a}}}
	s := Service{Store: store}
	r, err := s.Query(t.Context(), f, "accounts")
	if err != nil || r.Total != 0 || r.State != "empty" || len(store.readIDs) != 0 {
		t.Fatal(r, err, store.readIDs)
	}
	f.AllowedAppIDs = []string{"wx", "wx"}
	r, err = s.Query(t.Context(), f, "metrics/mp_visit_pv")
	if err != nil || r.Total != 1 || r.Value == nil || *r.Value != 8400 || !slices.Equal(store.readIDs, []string{"wx"}) {
		t.Fatal(r, err, store.readIDs)
	}
	f.Page = 1_000_000
	r, err = s.Query(t.Context(), f, "accounts")
	if err != nil || r.Total != 1 || r.State != "ok" || r.Items == nil || len(r.Items) != 0 {
		t.Fatal(r, err)
	}
	f.AppID = "other"
	if _, err = s.Query(t.Context(), f, "accounts"); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal(err)
	}
}

func TestScopedOAAccountsAndStatus(t *testing.T) {
	f := Filter{Access: Access{OA: true}, Kind: "oa", End: "2026-12-28", Days: 7, AllowedAppIDs: []string{"a", "b", "c", "d"}}
	a := Account{AppID: "a", Type: 1, Verified: true, FuncIDs: []int{2}}
	b := Account{AppID: "b", Type: 1, Verified: true, FuncIDs: []int{7}}
	for i := range 14 {
		a.Days = append(a.Days, Day{Date: f.date(-i), Kind: "fans", State: "ok", Values: map[string]float64{"oa_new_user": 10, "oa_cancel_user": 0}})
		b.Days = append(b.Days, Day{Date: f.date(-i), Kind: "oa", State: "ok", Values: map[string]float64{"oa_read_daily_avg": 0, "oa_share_daily_avg": 0}})
	}
	c := Account{AppID: "c", Type: 1, Verified: true, FuncIDs: []int{7}, Days: []Day{{Date: f.End, Kind: "oa", State: "blocked", Message: "raw wx error"}}}
	d := Account{AppID: "d", Type: 1, Verified: true}
	s := Service{Store: &fakeStore{accounts: []Account{a, b, c, d}}}
	r, err := s.Query(t.Context(), f, "accounts")
	if err != nil || len(r.Items) != 2 || r.Items[0].AppID != "b" || len(r.Items[1].Values) != 1 || r.Items[1].Values["oa_new_user"] != 70 || r.Items[1].State != "" || r.Items[1].Message != "" {
		t.Fatal(r, err)
	}
	r, err = s.Query(t.Context(), f, "sync/status")
	if err != nil || r.TargetTotal != 4 || r.Total != 2 || r.Covered != 2 || r.Queried != 2 || r.State != "ok" {
		t.Fatal(r, err)
	}
	r, err = s.Query(t.Context(), f, "sync/accounts")
	if err != nil || r.Total != 4 || r.Items[0].State != "ok" || r.Items[0].Labels["fans"] != "ok" || r.Items[0].Labels["oa"] != "unauthorized" || r.Items[2].Labels["oa"] != "blocked" || strings.Contains(r.Items[2].Message, "raw") {
		t.Fatal(r, err)
	}
}

func TestScopedSourcesOnlyAcceptReportedIDs(t *testing.T) {
	f := Filter{Access: Access{MP: true}, Kind: "mp", End: "2026-12-28", Days: 7, Source: "2", AllowedAppIDs: []string{"wx"}, Limit: 1}
	a := Account{AppID: "wx", Type: 2, FuncIDs: []int{18}}
	for i := range 14 {
		a.Days = append(a.Days, Day{Kind: "sources", State: "empty", Date: f.date(-i)})
	}
	s := Service{Store: &fakeStore{accounts: []Account{a}}}
	for _, route := range []string{"sources/trend", "sources/accounts"} {
		if _, err := s.Query(t.Context(), f, route); !errors.Is(err, ErrInput) {
			t.Fatal(route, err)
		}
	}
	a.Days[0] = Day{Kind: "sources", State: "ok", Date: f.End, Groups: map[string][]Item{"sources": {
		{ID: "0", Name: "全部", Values: map[string]float64{"count": 10}},
		{ID: "1", Name: "搜索", Values: map[string]float64{"count": 8}},
		{ID: "2", Name: "其他", Values: map[string]float64{"count": 2}},
	}}}
	r, err := s.Query(t.Context(), f, "sources/trend")
	if err != nil || r.Value == nil || *r.Value != 2 {
		t.Fatal(r, err)
	}
	f.Source = "0"
	if _, err = s.Query(t.Context(), f, "sources/accounts"); !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
	f.Source = ""
	r, err = s.Query(t.Context(), f, "sources/distribution")
	if err != nil || r.Total != 2 || len(r.Items) != 1 || r.Items[0].Values["share_pct"] != 80 {
		t.Fatal(r, err)
	}
}

func TestScopedAdsFilterSlotAndOwnership(t *testing.T) {
	f := Filter{Access: Access{Ads: true}, End: "2026-12-28", Days: 7, Kind: "mp", AllowedAppIDs: []string{"wx"}, Slot: "banner"}
	a := Account{AppID: "wx", Type: 2}
	for i := range 14 {
		v := map[string]float64{"income": 100}
		a.Days = append(a.Days, Day{Kind: "publisher_ads", Date: f.date(-i), State: "ok", Values: v, Groups: map[string][]Item{"slots": {{ID: "banner", Values: v}}}},
			Day{Kind: "publisher_units", Date: f.date(-i), State: "ok", Groups: map[string][]Item{"units": {
				{ID: "banner", Labels: map[string]string{"slot": "other"}, Values: v},
				{ID: "real", Labels: map[string]string{"slot": "banner"}, Values: v},
			}}})
	}
	s := Service{Store: &fakeStore{accounts: []Account{a}}}
	r, err := s.Query(t.Context(), f, "publisher/units")
	if err != nil || r.Total != 1 || r.Items[0].ID != "real" {
		t.Fatal(r, err)
	}
	f.Group = "account"
	r, err = s.Query(t.Context(), f, "publisher/contributions")
	if err != nil || r.Total != 1 || r.Items[0].Values["income"] != 7 {
		t.Fatal(r, err)
	}
	f.Slot = "invalid"
	for _, route := range []string{"publisher/contributions", "publisher/units"} {
		if _, err = s.Query(t.Context(), f, route); !errors.Is(err, ErrInput) {
			t.Fatal(route, err)
		}
	}
}

func TestScopedMetricSamples(t *testing.T) {
	f := Filter{Access: Access{MP: true}, Kind: "mp", End: "2026-12-28", Days: 7, AllowedAppIDs: []string{"wx", "other"}}
	a, b := testAccount(f), testAccount(f)
	b.AppID = "other"
	b.Days[0].State = "error"
	a.Days[0].Updated = time.Now()
	s := Service{Store: &fakeStore{accounts: []Account{a, b}}}
	r, err := s.Query(t.Context(), f, "metrics/mp_visit_pv")
	if err != nil || r.Change != nil || r.Covered != 1 || r.UpdatedAt == "" || r.Samples["mp_visit_pv"].Current.Accounts != 1 || r.Samples["mp_visit_pv"].Previous.AccountDays != 7 || r.Samples["mp_visit_pv"].Reason != "partial_coverage" {
		t.Fatal(r, err)
	}
}

func TestScopedAdMissingDenominators(t *testing.T) {
	f := Filter{Access: Access{Ads: true}, Kind: "mp", End: "2026-12-28", Days: 7, AllowedAppIDs: []string{"wx"}}
	a := Account{Type: 2, AppID: "wx"}
	for i := range 14 {
		a.Days = append(a.Days, Day{Kind: "publisher_ads", State: "ok", Date: f.date(-i), Values: map[string]float64{"income": 1, "exposure": 0}},
			Day{Kind: "publisher_units", State: "ok", Date: f.date(-i), Groups: map[string][]Item{"units": {
				{ID: "one", Values: map[string]float64{"income": 1}},
				{ID: "two", Values: map[string]float64{"exposure": 1}},
			}}})
	}
	s := Service{Store: &fakeStore{accounts: []Account{a}}}
	r, err := s.Query(t.Context(), f, "publisher/metrics/ctr")
	if err != nil || r.Value != nil || r.Change != nil || r.Samples["ctr"].Current.Accounts != 0 || r.Samples["ctr"].Reason != "zero_denominator" {
		t.Fatal(r, err)
	}
	r, err = s.Query(t.Context(), f, "publisher/units")
	if err != nil || len(r.Items) != 2 {
		t.Fatal(r, err)
	}
	if _, ok := r.Items[0].Values["share_pct"]; ok {
		t.Fatal(r.Items)
	}
	a.Days[0].State = "empty"
	r, err = s.Query(t.Context(), f, "publisher/metrics/income")
	if err != nil || r.Change != nil || r.Samples["income"].Current.AccountDays != 6 || r.Samples["income"].Previous.AccountDays != 7 {
		t.Fatal(r, err)
	}
}

func TestScopedTopicsSamplesAndStaleness(t *testing.T) {
	f := Filter{Access: Access{MP: true}, Kind: "mp", End: "2026-12-28", Days: 7, AllowedAppIDs: []string{"wx"}}
	a := Account{Type: 2, AppID: "wx", FuncIDs: []int{18}, Days: []Day{
		{Kind: "pages", Date: f.End, State: "ok", Attempt: "error", Message: "raw", Groups: map[string][]Item{"pages": {{ID: "p", Values: map[string]float64{"pv": 12, "stay": 3}}}}},
		{Kind: "pages", Date: f.date(-1), State: "ok", Groups: map[string][]Item{"pages": {{ID: "p", Values: map[string]float64{"pv": 0, "stay": 42}}}}},
	}}
	s := Service{Store: &fakeStore{accounts: []Account{a}}}
	r, err := s.Query(t.Context(), f, "pages")
	if err != nil || r.State != "delayed" || strings.Contains(r.Message, "raw") || r.Items[0].Samples["pv"].Current.AccountDays != 2 || r.Items[0].Samples["stay"].Current.AccountDays != 1 {
		t.Fatal(r, err)
	}
}

func TestScopedSettlementID(t *testing.T) {
	f := Filter{Access: Access{Ads: true}, Kind: "mp", End: "2026-12-28", Days: 7, AllowedAppIDs: []string{"a", "b"}}
	bill := Item{ID: "same", Labels: map[string]string{"begin": "2026-12-16", "end": "2026-12-31", "status": "已结算"}, Values: map[string]float64{"amount": 100, "slot_banner": 100}}
	a := Account{AppID: "a", Type: 2, Days: []Day{{Kind: "publisher_settlements", Date: "2026-12-16", State: "ok", Groups: map[string][]Item{"settlements": {bill, bill}}}}}
	b := a
	b.AppID = "b"
	s := Service{Store: &fakeStore{accounts: []Account{a, b}}}
	r, err := s.Query(t.Context(), f, "publisher/settlements")
	if err != nil || r.Total != 2 || len(r.Items[0].Values) != 0 {
		t.Fatal(r, err)
	}
	f.AppID, f.ID = "b", "same"
	r, err = s.Query(t.Context(), f, "publisher/settlements/:id")
	if err != nil || r.Total != 1 || r.Items[0].ID != "slot_banner" || len(r.Items[0].Values) != 0 {
		t.Fatal(r, err)
	}
	f.ID = "unknown"
	if _, err = s.Query(t.Context(), f, "publisher/settlements/:id"); !errors.Is(err, ErrInput) {
		t.Fatal(err)
	}
}

func BenchmarkScopedAccounts30Days(b *testing.B) {
	f := Filter{Access: Access{MP: true}, Kind: "mp", End: "2026-12-28", Days: 30, Limit: 50}
	store := &fakeStore{}
	for i := range 100 {
		a := testAccount(f)
		a.AppID = "wx" + strconv.Itoa(i)
		store.accounts = append(store.accounts, a)
		f.AllowedAppIDs = append(f.AllowedAppIDs, a.AppID)
	}
	s := Service{Store: store}
	b.ResetTimer()
	for b.Loop() {
		r, err := s.Query(b.Context(), f, "accounts")
		if err != nil || r.Total != 100 || len(r.Items) != 50 {
			b.Fatal(r, err)
		}
		body, err := json.Marshal(r)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(len(body)), "bytes/response")
	}
}

func TestScopedOnlyRestrictions(t *testing.T) {
	f := Filter{publisher: true, Slot: "banner"}
	d := Day{State: "empty", Attempt: "error"}
	unit := Item{ID: "banner", Labels: map[string]string{"slot": "other"}}
	if !f.emptyAdDay(d) || !f.matchesSlot("ads/units", unit) {
		t.Fatal("dashboard behavior changed")
	}
	f.AllowedAppIDs = []string{"wx"}
	if f.emptyAdDay(d) || f.matchesSlot("ads/units", unit) {
		t.Fatal("invalid scoped empty or slot")
	}
}
