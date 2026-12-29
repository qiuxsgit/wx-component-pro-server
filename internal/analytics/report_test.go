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
