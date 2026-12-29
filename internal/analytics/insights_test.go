package analytics

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func testAccount(f Filter) Account {
	a := Account{AppID: "wx", Name: "示例", Type: 2, FuncIDs: []int{18, 135}}
	for i := range 2 * f.Days {
		date := f.date(-i)
		uv, amount := 300., 15000.
		if i < f.Days {
			uv, amount = 600, 12000
		}
		a.Days = append(a.Days, Day{Date: date, Kind: "mp", State: "ok", Values: map[string]float64{"mp_visit_uv_daily_avg": uv, "mp_visit_pv": uv * 2}},
			Day{Date: date, Kind: "ads", State: "ok", Values: map[string]float64{"income": amount, "exposure": 1200, "clicks": 12, "requests": 1400, "ecpm": 300.0}})
	}
	return a
}
func TestIncomeEvidenceGrants(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{Ads: true}, AppID: "wx"}
	a := testAccount(f)
	r := report(f, "ads/insights", []Account{a})
	if len(r.Items) != 1 || r.Items[0].Rule != "income" || r.Items[0].Values["value"] != 840 {
		t.Fatalf("finance-only: %+v", r)
	}
	f.Rule = "income"
	evidence := report(f, "ads/insights/:rule/evidence", []Account{a})
	raw, _ := json.Marshal(evidence)
	if len(evidence.Items) != 3 || strings.Contains(string(raw), "访问") || strings.Contains(string(raw), "traffic_income") {
		t.Fatalf("leak %s", raw)
	}
	f.MP = true
	r = report(f, "ads/insights", []Account{a})
	if len(r.Items) != 1 || r.Items[0].Rule != "traffic_income" {
		t.Fatal(r)
	}
	f.Rule = "traffic_income"
	evidence = report(f, "ads/insights/:rule/evidence", []Account{a})
	if len(evidence.Items) != 4 || evidence.Items[3].Values["value"] != 600 {
		t.Fatal(evidence)
	}
	a.Days[1].State = "delayed"
	if got := report(f, "ads/insights", []Account{a}); got.Total != 0 {
		t.Fatal("delayed ad produced insight", got)
	}
}
func TestWeightedAndMissingAds(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{Ads: true}}
	a := testAccount(f)
	a.Days[1].Values["exposure"] = 7200
	a.Days[1].Values["ecpm"] = 100
	if v := metric(f, []Account{a}, "ecpm").Value; v == nil || *v != 2 {
		t.Fatal("weighted ecpm", v)
	}
	delete(a.Days[1].Values, "clicks")
	r := adsReport(f, "ads/contributions", []Account{a})
	if _, ok := r.Items[0].Values["ctr"]; ok {
		t.Fatal("missing clicks counted as zero")
	}
}
func TestZeroExposureAndStaleComparison(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{Ads: true, MP: true}, Kind: "mp"}
	a := testAccount(f)
	d := &a.Days[1]
	d.Values["exposure"] = 0
	d.Values["clicks"] = 0
	delete(d.Values, "ecpm")
	v := metric(f, []Account{a}, "ecpm")
	if v.Value == nil || *v.Value != 3 || v.Points[6].Value != nil {
		t.Fatalf("ecpm=%+v", v)
	}
	d.Attempt = "error"
	r := adsReport(f, "ads/contributions", []Account{a})
	if r.Items[0].Values["ecpm"] != 3 || r.State != "delayed" {
		t.Fatal("stale or zero views", r)
	}
	if _, ok := r.Items[0].Values["change"]; ok {
		t.Fatal("stale comparison")
	}
	if insights(f, []Account{a}, "ads/insights").Total != 0 {
		t.Fatal("stale insight")
	}
	for i := range 14 {
		a.Days = append(a.Days, Day{Date: f.date(-i), Kind: "sources", State: "ok", Groups: map[string][]Item{"sources": {{ID: "2", Name: "搜索", Values: map[string]float64{"count": 100}}}}})
	}
	a.Days[len(a.Days)-1].Attempt = "delayed"
	r = sources(f, "sources/comparison", []Account{a})
	if _, ok := r.Items[0].Values["change"]; ok || r.State != "delayed" {
		t.Fatal(r)
	}
}
func TestSettlementsOverlap(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-19", Access: Access{Ads: true}}
	v := Item{ID: "bill", Labels: map[string]string{"begin": "2026-12-01", "end": "2026-12-15", "status": "已结算"}, Values: map[string]float64{"amount": 193003}}
	a := testAccount(f)
	a.Days = append(a.Days, Day{Date: "2026-12-01", Kind: "settlements", State: "ok", Groups: map[string][]Item{"settlements": {v, v}}})
	r := report(f, "ads/settlements", []Account{a})
	if r.Total != 1 || r.State != "ok" || r.Message != "" || r.Items[0].Labels["status"] != "已结算" {
		t.Fatalf("%+v", r)
	}
	b, _ := json.Marshal(r)
	if strings.Contains(string(b), "193003") {
		t.Fatal("unverified amount leaked")
	}
	if totals := report(f, "ads/settlement-totals/revenue", []Account{a}); totals.Message != "" || totals.Value != nil || totals.State != "empty" {
		t.Fatalf("unexpected totals: %+v", totals)
	}
	f.End = "2026-12-22"
	if report(f, "ads/settlements", []Account{a}).Total != 0 {
		t.Fatal("outside range")
	}
}
func TestDailyWindowsAfterTransfer(t *testing.T) {
	a := Account{AppID: "wx", TenantID: 1, Binding: "42", Authorized: time.Unix(2, 0)}
	b := a
	b.TenantID = 2
	b.Binding = "43"
	if lockKey(a) == lockKey(b) {
		t.Fatal("reused old scope")
	}
	b.Authorized = time.Unix(3, 0)
	if checkpoint(a, time.Now()) == checkpoint(b, time.Now()) {
		t.Fatal("reauthorization lost")
	}
	spans := windows(Filter{End: "2026-12-28"}, "oa", nil, false)
	if len(spans) != 9 || spans[8].begin != "2026-10-30" {
		t.Fatal(spans)
	}
}
