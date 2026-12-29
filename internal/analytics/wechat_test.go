package analytics

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func fetchFixture(t *testing.T, kind, begin, end, path, action, body string) []Day {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var data map[string]any
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil || r.Method != "POST" || q.Get("access_token") != "test" || q.Get("action") != action || r.URL.Path != path {
			t.Errorf("request %s: %v", r.URL, err)
		}
		if action == "" {
			if data["begin_date"] != strings.ReplaceAll(begin, "-", "") || data["end_date"] != strings.ReplaceAll(end, "-", "") {
				t.Errorf("dates: %v", data)
			}
		} else if data["start_date"] != begin || data["end_date"] != end || data["page"] != float64(1) {
			t.Errorf("ad request: %v", data)
		}
		_, _ = io.WriteString(w, body)
	}))
	defer s.Close()
	got, err := FetchWeChat(t.Context(), wxopen.NewClient(wxopen.WithBaseURL(s.URL)), "test", kind, begin, end)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range got {
		if d.State != "ok" || d.Kind != kind {
			t.Fatalf("unexpected day %+v", d)
		}
	}
	return got
}

func TestWeChatDaily(t *testing.T) {
	const day = "2020-03-11"
	get := func(kind, path, body string) []Day {
		return fetchFixture(t, kind, day, day, "/datacube/getweanalysisappid"+path, "", body)
	}
	d := get("mp", "dailyvisittrend", `{"list":[{"ref_date":"20200311","visit_uv":327,"visit_pv":0,"visit_uv_new":null,"session_cnt":4,"stay_time_session":1.2,"visit_depth":3}]}`)[0]
	if d.Date != day || d.Values["mp_visit_uv_daily_avg"] != 327 || d.Values["mp_session_cnt"] != 4 || d.Values["stay_time_session"] != 1.2 || d.Values["visit_depth"] != 3 || len(d.Values) != 5 {
		t.Fatalf("%+v", d)
	}
	if _, ok := d.Values["mp_visit_pv"]; !ok {
		t.Fatal("explicit zero lost")
	}
	if rows := get("mp", "dailyvisittrend", `{"list":[]}`); len(rows) != 0 {
		t.Fatalf("fabricated stats: %v", rows)
	}
	s := get("sources", "visitdistribution", `{"ref_date":"20200311","list":[{"index":"access_source_session_cnt","item_list":[{"key":0,"value":40},{"key":2,"value":35},{"key":1}]},{"index":"access_depth_info","item_list":[{"key":2,"value":50}]}]}`)[0].Groups["sources"]
	if len(s) != 1 || s[0].Name != "搜索" || s[0].Values["count"] != 35 {
		t.Fatalf("%+v", s)
	}
	p := get("pages", "visitpage", `{"ref_date":"20200311","list":[{"page_path":"a/b","page_visit_pv":12,"page_staytime_pv":2.4}]}`)[0].Groups["pages"]
	if p[0].ID != "a/b" || p[0].Values["pv"] != 12 || p[0].Values["stay"] != 2.4 || len(p[0].Values) != 2 {
		t.Fatalf("%+v", p)
	}
	r := get("retention", "dailyretaininfo", `{"ref_date":"20200311","visit_uv_new":[{"key":1,"value":0},{"key":0,"value":17}],"visit_uv":[{"key":7,"value":5},{"key":0,"value":125}]}`)[0].Groups["retention"]
	if len(r) != 2 || r[0].ID != "new_1" || r[0].Values["base"] != 17 || r[1].ID != "active_7" || r[1].Values["base"] != 125 || r[1].Values["count"] != 5 {
		t.Fatalf("%+v", r)
	}
}

func TestWeChatPortrait(t *testing.T) {
	d := time.Now().In(time.FixedZone("CST", 8*3600)).AddDate(0, 0, -1)
	day := d.Format(time.DateOnly)
	body := `{"ref_date":"` + d.Format("20060102") + `","visit_uv":{"city":[{"id":5,"name":"广州","value":5}]},"visit_uv_new":{"devices":[{"name":"mobile","value":2}]}}`
	p := fetchFixture(t, "portrait", day, day, "/datacube/getweanalysisappiduserportrait", "", body)[0].Groups["portrait"]
	if len(p) != 2 || p[0].Labels["cohort"] != "new" || p[1].Labels["dimension"] != "city" || p[1].Values["count"] != 5 {
		t.Fatalf("%+v", p)
	}
}

func TestWeChatAds(t *testing.T) {
	const path = "/wxa/operationams"
	rows := fetchFixture(t, "ads", "2020-03-10", "2020-03-11", path, "agency_get_adpos_genenral", `{
		"summary":{"publisher_income":999},"total_num":2,"list":[
		{"date":"2020-03-10","ad_slot":"banner","publisher_income":120,"exposure_count":100,"ecpm":32,"click_count":1,"req_succ_count":101},
		{"date":"2020-03-10","ad_slot":"video","publisher_income":100,"exposure_count":300,"ecpm":36,"click_count":4}]}`)
	if len(rows) != 1 || rows[0].Date != "2020-03-10" || rows[0].Values["income"] != 220 || rows[0].Values["ecpm"] != 35 || rows[0].Values["clicks"] != 5 || len(rows[0].Groups["slots"]) != 2 {
		t.Fatalf("%+v", rows)
	}
	if _, ok := rows[0].Values["requests"]; ok {
		t.Fatal("partial sum presented as complete")
	}
	units := fetchFixture(t, "units", "2020-03-10", "2020-03-11", path, "agency_get_adunit_general", `{
		"total_num":2,"list":[
		{"ad_unit_id":"u","ad_unit_name":"广告","stat_item":{"date":"2020-03-11","ad_slot":"banner","publisher_income":12}},
		{"ad_unit_id":"v","ad_unit_name":"广告2","stat_item":[{"date":"2020-03-10","ad_slot":"video","publisher_income":14}]}]}`)
	if len(units) != 2 || units[0].Values != nil || units[0].Groups["units"][0].Labels["slot"] != "video" || units[1].Groups["units"][0].Values["income"] != 12 {
		t.Fatalf("%+v", units)
	}
}

func TestWeChatSettlements(t *testing.T) {
	get := func(begin, end string) []Day {
		return fetchFixture(t, "settlements", begin, end, "/wxa/operationams", "agency_get_settlement", `{
		"body":"secret","revenue_all":500,"penalty_all":0,"settled_revenue_all":250,"total_num":3,"settlement_list":[
		{"month":"202002","order":2,"sett_no":"a","sett_status":5,"date":"2020-03-20","settled_revenue":17,"slot_revenue":[{"slot_id":"banner","slot_settled_revenue":17}]},
		{"month":"202002","order":2,"sett_no":"a","sett_status":4,"date":"2020-03-19","settled_revenue":17},
		{"month":"202002","order":2,"sett_no":"b","sett_status":3,"date":"2020-03-18","settled_revenue":23}]}`)
	}
	a, b := get("2020-02-15", "2020-02-20"), get("2020-02-21", "2020-03-10")
	for _, rows := range [][]Day{a, b} {
		if len(rows) != 2 || rows[0].Date != "2020-02-16" || rows[1].Values["revenue"] != 500 || len(rows[1].Values) != 3 {
			t.Fatalf("%+v", rows)
		}
		it := rows[0].Groups["settlements"]
		if len(it) != 2 || it[0].ID != "202002_2_a" || it[0].Labels["end"] != "2020-02-29" || it[0].Labels["status"] != "已付款" || it[1].Labels["status"] != "已结算" || it[0].Values["amount"] != 17 || it[0].Values["slot_banner"] != 17 {
			t.Fatalf("%+v", it)
		}
		data, _ := json.Marshal(rows)
		if strings.Contains(string(data), "secret") {
			t.Fatal("leaked body")
		}
	}
}

func TestWeChatIssues(t *testing.T) {
	for _, tc := range []struct {
		code        int
		state, part string
	}{{1735, "blocked", "代运营签约"}, {61007, "blocked", "61007"}, {61003, "blocked", "61003"}, {50001, "blocked", "50001"}, {61004, "error", "61004"}, {61503, "delayed", "61503"}, {61504, "delayed", "61504"}, {41234, "error", "41234"}, {1737, "delayed", "频繁"}, {2009, "blocked", "流量主"}, {2056, "blocked", "服务商"}, {48001, "blocked", "授权"}, {-1, "error", "失败"}} {
		s, m := WeChatIssue(&wxopen.APIError{ErrCode: tc.code, ErrMsg: "secret"})
		if s != tc.state || !strings.Contains(m, tc.part) || strings.Contains(m, "secret") {
			t.Errorf("code %d: %s %s", tc.code, s, m)
		}
	}
}

func TestWeChatRejectsBrokenInput(t *testing.T) {
	for _, tc := range []struct{ kind, body string }{
		{"mp", `{"list":[{"ref_date":"20200312","visit_uv":4}]}`},
		{"ads", `{"total_num":2,"list":[{"date":"2020-03-11","ad_slot":"banner","publisher_income":30},{"date":"2020-03-11","ad_slot":"banner","publisher_income":30}]}`},
		{"ads", `{"total_num":2,"list":[{"date":"2020-03-11","ad_slot":"banner","publisher_income":120},{"date":"2020-03-11","ad_slot":"video"}]}`},
		{"units", `{"total_num":1,"list":[{"ad_unit_id":"ad","stat_item":[{"date":"2020-03-11","ad_slot":"video","publisher_income":30},{"date":"2020-03-11","ad_slot":"video","publisher_income":30}]}]}`},
		{"settlements", `{"total_num":1,"settlement_list":[{"month":"202003","order":3,"sett_no":"a"}]}`},
		{"settlements", `{"revenue_all":200,"total_num":2,"settlement_list":[{"month":"202003","order":1,"settled_revenue":10},{"month":"202003","order":1,"sett_no":"","settled_revenue":20}]}`},
		{"settlements", `{"total_num":1,"settlement_list":[{"month":"202003","order":1,"sett_no":"  "}]}`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer s.Close()
			rows, err := FetchWeChat(t.Context(), wxopen.NewClient(wxopen.WithBaseURL(s.URL)), "test", tc.kind, "2020-03-11", "2020-03-11")
			if err == nil || len(rows) != 0 {
				t.Fatalf("unexpected rows %+v err %v", rows, err)
			}
		})
	}
}

func TestWeChatSettlementTotalsWithoutBill(t *testing.T) {
	rows := fetchFixture(t, "settlements", "2020-03-01", "2020-03-16", "/wxa/operationams", "agency_get_settlement", `{"total_num":0,"revenue_all":200,"settlement_list":[]}`)
	if len(rows) != 1 || rows[0].Date != "2020-03-16" || rows[0].Values["revenue"] != 200 || len(rows[0].Groups) != 0 {
		t.Fatalf("%+v", rows)
	}
}

func TestWeChatInvalidDates(t *testing.T) {
	for _, kind := range []string{"mp", "retention", "sources", "pages"} {
		if _, err := FetchWeChat(t.Context(), nil, "", kind, "2020-03-01", "2020-03-02"); err != ErrInput {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if rows, err := FetchWeChat(t.Context(), nil, "", "portrait", "2020-03-01", "2020-03-02"); err != nil || len(rows) != 0 {
		t.Fatalf("historic portrait: %v, %v", rows, err)
	}
}
