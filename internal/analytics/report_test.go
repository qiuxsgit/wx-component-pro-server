package analytics

import (
	"testing"
	"time"
)

func TestFinanceIsolation(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{Ads: true}}
	for _, tc := range []struct {
		route string
		ok    bool
	}{{"ads/metrics/income", true}, {"ads/settlements", true}, {"ads/efficiency", false}, {"metrics/mp_visit_pv", false}, {"accounts", false}, {"ads/insights/traffic_income/evidence", false}} {
		if ok := f.allowed(tc.route); ok != tc.ok {
			t.Errorf("%s access=%v", tc.route, ok)
		}
	}
}
func TestPartialCoverageComparesIdenticalAccounts(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{MP: true, Ads: true}}
	a := testAccount(f)
	b := testAccount(f)
	b.AppID = "other"
	b.Days[1].State = "error"
	r := metric(f, []Account{a, b}, "income")
	if r.Value == nil || *r.Value != 840 || r.Covered != 1 || r.Total != 2 || r.State != "partial" {
		t.Fatalf("failed account should not blank out peers: %+v", r)
	}
}

func TestMetricCoverage(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{MP: true}}
	a := Account{AppID: "wx", Type: 2, FuncIDs: []int{18}}
	for i := range 14 {
		d := time.Date(2026, 12, 15+i, 0, 0, 0, 0, time.UTC)
		a.Days = append(a.Days, Day{Date: d.Format(time.DateOnly), Kind: "mp", State: "ok", Values: map[string]float64{"mp_visit_pv": float64(i / 7)}})
	}
	r := report(f, "metrics/mp_visit_pv", []Account{a})
	if r.Value == nil || *r.Value != 7 || r.Previous == nil || *r.Previous != 0 || r.Change != nil {
		t.Fatalf("zero denominator: %+v", r)
	}
	a.Days = a.Days[:13]
	r = report(f, "metrics/mp_visit_pv", []Account{a})
	if r.Change != nil || r.Value != nil || r.Points[6].Value != nil {
		t.Fatalf("missing day fabricated %+v", r)
	}
}

func TestConfirmedEmptyCountsAsZeroWithoutDroppingAccounts(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{MP: true}}
	a, b := testAccount(f), testAccount(f)
	b.AppID = "other"
	b.Days[0] = Day{Kind: "mp", Date: f.End, State: "empty", Attempt: "empty"}
	r := metric(f, []Account{a, b}, "mp_visit_uv_daily_avg")
	if r.State != "ok" || r.Covered != 2 || r.Value == nil || *r.Value != 7800.0/7 || r.Change == nil || *r.Points[6].Value != 600 {
		t.Fatalf("current period: %+v", r)
	}
	r = metric(f, []Account{b}, "mp_visit_pv")
	if r.Value == nil || *r.Value != 7200 || r.Points[6].Value == nil || *r.Points[6].Value != 0 {
		t.Fatalf("daily sum: %+v", r)
	}
	for _, state := range []string{"error", "delayed", "blocked"} {
		b.Days[0].Attempt = state
		r = metric(f, []Account{b}, "mp_visit_pv")
		if r.Value != nil || r.Points[6].Value != nil || r.Change != nil {
			t.Fatalf("fabricated %s: %+v", state, r)
		}
	}
}

func TestEmptyFollowsAndSources(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Kind: "oa", Access: Access{OA: true}}
	a := Account{Type: 1, Verified: true, FuncIDs: []int{2}}
	for i := range 14 {
		a.Days = append(a.Days, Day{Kind: "fans", Date: f.date(-i), State: "empty", Attempt: "empty"})
	}
	r := metric(f, []Account{a}, "oa_new_user")
	if r.State != "ok" || r.Value == nil || *r.Value != 0 || r.Change != nil {
		t.Fatal(r)
	}
	a.Days[0] = Day{Kind: "fans", Date: f.End, State: "ok", Values: map[string]float64{"oa_new_user": 3}, Groups: map[string][]Item{"follow_sources": {{ID: "1", Name: "搜索", Values: map[string]float64{"count": 3}}}}}
	r = sources(f, "follow-sources", []Account{a})
	if r.State != "ok" || r.Value == nil || *r.Value != 3 {
		t.Fatal(r)
	}
}

func TestSourcesDistinguishPeriodAndQueryErrors(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Kind: "mp", Access: Access{MP: true}, Source: "1"}
	a := Account{Type: 2, Name: "甲", FuncIDs: []int{18}}
	for i := range 14 {
		a.Days = append(a.Days, Day{Kind: "sources", Date: f.date(-i), State: "empty", Attempt: "empty"})
	}
	a.Days[0] = Day{Kind: "sources", Date: f.End, State: "ok", Groups: map[string][]Item{"sources": {{ID: "1", Name: "搜索", Values: map[string]float64{"count": 3}}}}}
	r := sources(f, "sources/comparison", []Account{a})
	if r.State != "ok" || r.Value == nil || *r.Value != 3 || len(r.Items) != 1 {
		t.Fatal(r)
	}
	if v, ok := r.Items[0].Values["previous"]; !ok || v != 0 {
		t.Fatal(r.Items)
	}
	a.Days[0].Date, a.Days[7].Date = a.Days[7].Date, a.Days[0].Date
	r = sources(f, "sources/comparison", []Account{a})
	if r.Value == nil || *r.Value != 0 || len(r.Items) != 1 || r.Items[0].Values["change"] != -100 {
		t.Fatal(r)
	}
	a.Days[0].Date, a.Days[7].Date = a.Days[7].Date, a.Days[0].Date
	a.Days[9] = Day{Kind: "sources", Date: f.date(-9), State: "delayed", Message: "微信 61504"}
	if r = sources(f, "sources/distribution", []Account{a}); r.State != "ok" {
		t.Fatal(r)
	}
	if r = sources(f, "sources/comparison", []Account{a}); r.State != "partial" || r.Message == "" {
		t.Fatal(r)
	}
	a.Days[2] = Day{Kind: "sources", Date: f.date(-2), State: "error", Message: "连接异常"}
	if r = sources(f, "sources/distribution", []Account{a}); r.State != "partial" || r.Message == "" {
		t.Fatal(r)
	}
}

func TestAdContributionExcludesIncompleteAccounts(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{Ads: true}}
	a, b := Account{AppID: "a", Type: 2, FuncIDs: []int{135}}, Account{AppID: "b", Type: 2, FuncIDs: []int{135}}
	for i := range 14 {
		for _, account := range []*Account{&a, &b} {
			if account == &b && i > 0 && i < 7 {
				continue
			}
			values := map[string]float64{"income": 1000}
			if account == &b {
				values["income"] = 3000
			}
			account.Days = append(account.Days, Day{Kind: "ads", State: "ok", Date: f.date(-i), Values: values, Groups: map[string][]Item{"slots": {{ID: "banner", Values: values}}}})
		}
	}
	for _, f.Group = range []string{"account", "slot"} {
		r := adsReport(f, "ads/contributions", []Account{a, b})
		if r.State != "partial" || r.Message == "" || len(r.Items) == 0 || r.Items[0].Values["income"] != 70 || r.Items[0].Values["share_pct"] != 100 {
			t.Fatalf("%s: incomplete income counted: %+v", f.Group, r)
		}
		if f.Group == "account" {
			if len(r.Items) != 2 || r.Items[1].AppID != "b" || len(r.Items[1].Values) > 0 || r.Items[1].Message == "" {
				t.Fatalf("missing account not explained: %+v", r.Items)
			}
		} else if len(r.Items) != 1 {
			t.Fatal(r.Items)
		}
	}
}
