package projectmcp

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func statsAccess(grants ...string) access {
	return access{role: tenantperm.RoleOwner, token: project.Token{Grants: grants, AppIDs: []string{"mp", "fans", "oa", "ads"}}, accounts: []target{
		{AppID: "mp", Kind: 2, Binding: "1", Status: 1, Funcs: []int{18}},
		{AppID: "fans", Kind: 1, Binding: "2", Status: 1, Funcs: []int{2}, Verified: true},
		{AppID: "oa", Kind: 1, Binding: "3", Status: 1, Funcs: []int{7}, Verified: true},
		{AppID: "ads", Kind: 2, Binding: "4", Status: 1, Funcs: []int{135}},
	}}
}

func TestStatisticsGrantBoundaries(t *testing.T) {
	a := statsAccess("mp.read", "oa.analytics", "project.read")
	if a.visible("get_mp_analytics") || a.visible("get_oa_analytics") || a.visible("get_analytics_sync_status") {
		t.Fatal("old token expanded")
	}
	if ValidToken(project.Token{Grants: []string{"analytics.project_filter"}, All: true}) {
		t.Fatal("filter without a domain")
	}
	a = statsAccess("oa.workspace_analytics")
	if !ValidToken(a.token) || !a.visible("get_analytics_sync_status") || !a.visible("get_oa_analytics") || a.visible("get_analytics_report") || a.visible("get_mp_analytics") {
		t.Fatal("wrong local domain")
	}
	a.accounts = a.accounts[1:2]
	if a.visible("get_oa_read_sources") || !a.visible("get_oa_analytics") {
		t.Fatal("fans-only account")
	}
	a.accounts[0].Funcs = nil
	if a.visible("get_oa_analytics") || !a.visible("get_analytics_sync_status") {
		t.Fatal("only status expected")
	}
	a.role = tenantperm.RoleUser
	if a.visible("get_analytics_sync_status") {
		t.Fatal("member permission revoked")
	}
}

func TestStatisticsArguments(t *testing.T) {
	a := statsAccess("mp.analytics", "mp.ad_revenue", "oa.workspace_analytics")
	for _, tt := range []struct {
		name, raw string
		want      error
	}{
		{"get_mp_analytics", `{"view":"metric","metric":"mp_visit_pv"}`, nil},
		{"get_mp_analytics", `{"view":"metric","metric":"oa_new_user"}`, project.ErrInput},
		{"get_mp_analytics", `{"view":"accounts","project_id":"1"}`, tenant.ErrForbidden},
		{"get_mp_analytics", `{"view":"accounts","days":0}`, project.ErrInput},
		{"get_mp_analytics", `{"view":"accounts","appid":""}`, project.ErrInput},
		{"get_mp_analytics", `{"view":"accounts","metric":"mp_visit_pv"}`, project.ErrInput},
		{"get_mp_pages", `{"page":0}`, project.ErrInput},
		{"get_mp_pages", `{"limit":51}`, project.ErrInput},
		{"get_mp_pages", `{"limit":0}`, project.ErrInput},
		{"get_mp_pages", `{"end":"2200-01-01"}`, project.ErrInput},
		{"get_mp_portrait", `{"days":7}`, project.ErrInput},
		{"get_mp_traffic_sources", `{"view":"accounts"}`, project.ErrInput},
		{"get_mp_traffic_sources", `{"view":"trend","source":"2","page":1}`, project.ErrInput},
		{"get_mp_traffic_sources", `{"view":"comparison","limit":50}`, nil},
		{"get_oa_read_sources", `{"view":"trend","source":"推荐","appid":"oa"}`, nil},
		{"get_oa_analytics", `{"view":"articles","appid":"fans"}`, tenant.ErrForbidden},
		{"get_oa_analytics", `{"view":"accounts","appid":"fans"}`, nil},
		{"get_ad_revenue", `{"scope":"publisher","view":"efficiency","appid":"ads"}`, tenant.ErrForbidden},
		{"get_ad_revenue", `{"scope":"publisher","view":"efficiency","appid":"mp"}`, nil},
		{"get_ad_revenue", `{"scope":"publisher","view":"contributions","group":"slot","slot":"x"}`, project.ErrInput},
		{"get_ad_revenue", `{"scope":"publisher","view":"contributions","group":"account","slot":"x"}`, nil},
		{"get_ad_settlements", `{"scope":"publisher","view":"detail","id":"1"}`, project.ErrInput},
		{"get_ad_units", `{"scope":"ads","view":"inventory"}`, project.ErrInput},
		{"get_analytics_sync_status", `{"scope":"ads","view":"summary"}`, tenant.ErrForbidden},
		{"get_analytics_sync_status", `{"scope":"oa","view":"accounts","appid":"mp"}`, tenant.ErrForbidden},
		{"get_analytics_sync_status", `{"scope":"mp","view":"projects"}`, tenant.ErrForbidden},
	} {
		_, err := a.statRequest(tt.name, json.RawMessage(tt.raw))
		if !errors.Is(err, tt.want) {
			t.Errorf("%s %s: got %v, want %v", tt.name, tt.raw, err, tt.want)
		}
	}
}

func TestStatDiscovery(t *testing.T) {
	a := statsAccess("mp.ad_revenue", "mp.analytics")
	a.agency = true
	q, err := a.statRequest("get_mp_analytics", []byte(`{"view":"accounts"}`))
	if err != nil || !slices.Equal(q.filter.AllowedAppIDs, []string{"mp"}) || q.filter.Days != 14 || q.filter.Limit != 20 {
		t.Fatal(q, err)
	}
	_, err = a.statRequest("get_ad_revenue", []byte(`{"scope":"ads","view":"efficiency","appid":"ads"}`))
	if !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("merged separate account permissions")
	}
	a.token.Grants = []string{"mp.ad_revenue"}
	b, _ := json.Marshal(extra["get_ad_revenue"].schema("get_ad_revenue", a))
	if strings.Contains(string(b), "efficiency") || strings.Contains(string(b), "project_id") {
		t.Fatal(string(b))
	}
}

func TestStatStatusAndUnits(t *testing.T) {
	a := statsAccess(mpStats, oaStats, adStats)
	status := extra[syncStatus].schema(syncStatus, a)["properties"].(map[string]any)
	scopes := status["scope"].(map[string]any)["enum"].([]string)
	if !slices.Equal(scopes, []string{"mp", "oa", "publisher"}) {
		t.Fatal(scopes)
	}
	if _, ok := status["project_id"]; ok {
		t.Fatal("project filter available without permission")
	}
	a.agency = true
	if _, err := a.statRequest(syncStatus, []byte(`{"view":"summary","scope":"ads"}`)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, args, key, want string }{
		{"get_oa_analytics", `{"view":"articles"}`, "finish", "ratio"},
		{"get_oa_analytics", `{"view":"follow_sources"}`, "value", "users"},
		{"get_ad_revenue", `{"view":"metric","metric":"ctr","scope":"publisher"}`, "value", "percent"},
		{"get_mp_traffic_sources", `{"view":"distribution"}`, "count", "sessions"},
	} {
		q, err := a.statRequest(tc.name, []byte(tc.args))
		if err != nil {
			t.Fatal(err)
		}
		out := q.response(analytics.Result{Items: []analytics.Item{{Values: map[string]float64{tc.key: 1}}}})
		if units := out["units"].(map[string]string); units[tc.key] != tc.want {
			t.Fatal(tc, units)
		}
	}
}
