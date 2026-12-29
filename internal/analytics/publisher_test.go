package analytics

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestPublisherAPI(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/publisher/stat" || q.Get("access_token") != "test&token" || q.Get("page_size") != "90" {
			t.Error("unexpected publisher request")
		}
		if q.Get("action") != "get_adunit_list" && (q.Get("start_date") != "2026-01-01" || q.Get("end_date") != "2026-01-02") {
			t.Error("range")
		}
		switch q.Get("action") {
		case "publisher_adpos_general":
			if q.Get("page") == "1" {
				_, _ = io.WriteString(w, `{"base_resp":{"ret":0},"total_num":2,"list":[{"date":"2026-01-01","ad_slot":"banner","income":102,"publisher_income":999,"ecpm":0.5}]}`)
			} else {
				_, _ = io.WriteString(w, `{"total_num":2,"list":[{"date":"2026-01-02","ad_slot":"banner","income":0}]}`)
			}
		case "publisher_adunit_general":
			_, _ = io.WriteString(w, `{"total_num":1,"list":[{"ad_unit_id":"unit","ad_unit_name":"封面","stat_item":{"date":"2026-01-01","ad_slot":"banner","income":24}}]}`)
		case "publisher_settlement":
			_, _ = io.WriteString(w, `{"total_num":1,"settlement_list":[{"month":"202601","order":1,"sett_status":5,"sett_no":"test"}]}`)
		case "get_adunit_list":
			if q.Has("start_date") {
				t.Error("inventory has no date range")
			}
			_, _ = io.WriteString(w, `{"total_num":1,"ad_unit":[{"ad_unit_id":"unit","ad_unit_status":"AD_UNIT_STATUS_ON","ad_unit_name":"封面","ad_slot":"banner","ad_unit_size":[{"width":123,"height":456}]}]}`)
		default:
			t.Error("unexpected action")
		}
	}))
	defer s.Close()
	for _, kind := range []string{"publisher_ads", "publisher_units", "publisher_settlements", "publisher_inventory"} {
		rows, err := FetchWeChat(t.Context(), wxopen.NewClient(wxopen.WithBaseURL(s.URL)), "test&token", kind, "2026-01-01", "2026-01-02")
		if err != nil || len(rows) == 0 || rows[0].Kind != kind {
			t.Fatalf("%s: %+v %v", kind, rows, err)
		}
		switch kind {
		case "publisher_ads":
			if len(rows) != 2 || rows[0].Values["income"] != 102 || rows[1].Values["income"] != 0 {
				t.Fatal(rows)
			}
		case "publisher_units":
			if rows[0].Groups["units"][0].Values["income"] != 24 {
				t.Fatal(rows)
			}
		case "publisher_inventory":
			if rows[0].Groups["inventory"][0].Labels["size"] != "123 × 456" {
				t.Fatal(rows)
			}
		case "publisher_settlements":
			if rows[0].Groups["settlements"][0].Labels["status"] != "已付款" {
				t.Fatal(rows)
			}
		}
	}
}
func TestIgnoreIneligibleOnDashboard(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{MP: true, OA: true, Ads: true}, Kind: "mp"}
	good := testAccount(f)
	blocked := Account{Type: 2, AppID: "notallowed", FuncIDs: []int{18, 135}, Days: []Day{{Date: f.End, Kind: "mp", State: "blocked"}, {Date: f.End, Kind: "ads", State: "blocked"}}}
	missing := Account{Type: 2, AppID: "ungranted"}
	s := Service{Store: &fakeStore{accounts: []Account{good, blocked, missing}}, Cache: cache.NewLocal()}
	for _, route := range []string{"metrics/mp_visit_pv", "accounts", "ads/metrics/income", "ads/contributions"} {
		r, err := s.Query(t.Context(), f, route)
		if err != nil || r.State != "ok" || r.Total != 1 {
			t.Fatalf("route=%s result=%+v error=%v", route, r, err)
		}
	}
	f.Scope = "ads"
	r, err := s.Query(t.Context(), f, "sync/status")
	if err != nil || r.Covered != 1 || r.Total != 1 || r.State != "ok" {
		t.Fatal(r, err)
	}
}
func TestPublisherDoesNotRequireAgency(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{Ads: true}}
	a := testAccount(f)
	a.FuncIDs = nil
	for i := range a.Days {
		if a.Days[i].Kind == "ads" {
			a.Days[i].Kind = "publisher_ads"
		}
	}
	store := &fakeStore{accounts: []Account{a}}
	s := Service{Store: store}
	r, err := s.Query(t.Context(), f, "publisher/metrics/income")
	if err != nil || r.Value == nil || *r.Value != 840 || len(store.read) != 1 || store.read[0] != "publisher_ads" {
		t.Fatal(r, store.read, err)
	}
	f.Ads = false
	if _, err = s.Query(t.Context(), f, "publisher/metrics/income"); err == nil {
		t.Error("requires revenue grant")
	}
}

func TestSparsePublisherReport(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{Ads: true}}
	a := Account{AppID: "wx", Type: 2}
	for i := range 14 {
		a.Days = append(a.Days, Day{Date: f.date(-i), Kind: "publisher_ads", State: "empty"})
	}
	store := &fakeStore{accounts: []Account{a}}
	s := Service{Store: store}
	query := func(route string) Result {
		t.Helper()
		r, err := s.Query(t.Context(), f, "publisher/"+route)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := query("metrics/income"); r.State != "empty" || r.Value != nil {
		t.Fatal(r)
	}
	a.Days[1].State = "ok"
	a.Days[1].Values = map[string]float64{"income": 125, "exposure": 10, "requests": 20, "clicks": 3}
	if r := query("metrics/income"); r.State != "ok" || r.Value == nil || *r.Value != 1.25 || r.Previous != nil || r.Points[6].Value != nil {
		t.Fatal(r)
	}
	if r := query("daily"); r.Total != 1 || r.Items[0].Labels["date"] != "2026-12-27" || r.Items[0].Values["income"] != 1.25 || r.Items[0].Values["ctr"] != 30 || r.Items[0].Values["exposure_rate"] != 50 {
		t.Fatal(r)
	}
	if r := query("contributions"); r.Total != 1 || r.Items[0].Values["income"] != 1.25 {
		t.Fatal(r)
	}
}

func TestOAMetricsIgnoreOnlyUnauthorizedScopes(t *testing.T) {
	f := Filter{Days: 7, End: "2026-12-28", Access: Access{OA: true}, Kind: "oa"}
	a := Account{AppID: "ok", Type: 1, Verified: true, FuncIDs: []int{7}}
	for i := range 14 {
		a.Days = append(a.Days, Day{Date: f.date(-i), Kind: "oa", State: "ok", Values: map[string]float64{"oa_read_daily_avg": 50}, Groups: map[string][]Item{"sources": {{ID: "wechat", Name: "微信", Values: map[string]float64{"count": 12}}}}})
	}
	rows := []Account{a, {Type: 1, AppID: "fans", Verified: true, FuncIDs: []int{2}}, {Type: 1, AppID: "uncertified", FuncIDs: []int{2, 7}}}
	service := Service{Store: &fakeStore{accounts: rows}}
	for _, route := range []string{"metrics/oa_read_daily_avg", "sources/distribution"} {
		r, err := service.Query(t.Context(), f, route)
		if err != nil || r.Total != 1 || r.State != "ok" || r.Message != "" {
			t.Fatalf("%s: %+v %v", route, r, err)
		}
	}
}
