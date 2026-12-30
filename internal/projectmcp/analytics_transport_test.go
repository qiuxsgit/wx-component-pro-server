package projectmcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/analytics"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"github.com/DATA-DOG/go-sqlmock"
)

type snapshotStore struct {
	analytics.Store
	t *testing.T
}

func (s snapshotStore) Accounts(_ context.Context, f analytics.Filter) ([]analytics.Account, error) {
	if f.TenantID != 1 || f.UserID != 2 || !f.Owner || f.Kind != "oa" || !f.OA || f.MP || f.Ads || strings.Join(f.AllowedAppIDs, ",") != "wxB" {
		s.t.Fatal("bad query scope", f)
	}
	return []analytics.Account{{Type: 1, AppID: "wxB", Verified: true, FuncIDs: []int{7}}, {Type: 1, AppID: "wxHidden", Verified: true, FuncIDs: []int{7}}}, nil
}
func (s snapshotStore) Read(_ context.Context, rows []analytics.Account, kinds []string, _, end string) error {
	if len(rows) != 1 || rows[0].AppID != "wxB" || strings.Join(kinds, ",") != "oa" {
		s.t.Fatal("unfiltered read", rows, kinds)
	}
	rows[0].Days = []analytics.Day{{Date: end, Kind: "oa", State: "ok", Groups: map[string][]analytics.Item{"sources": {{ID: "推荐", Name: "推荐", Values: map[string]float64{"count": 392}}}}}}
	return nil
}
func statsHTTP(h http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "https://workspace.example/api/v1/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer wxcp_project_sample")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestLocalStatisticsTransport(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	origins := 0
	d := Services{Analytics: &analytics.Service{Store: snapshotStore{t: t}}, OA: &oaclient.Client{}, Origins: func(context.Context) (platformsetting.ConsoleOrigins, error) {
		origins++
		return platformsetting.ConsoleOrigins{}, errors.New("offline")
	}}
	h := New(&project.Store{DB: db}, oplog.NewRepository(db, idgen.New(cache.NewLocal(), 1, 1)), func(context.Context) (string, error) { return "https://workspace.example", nil }, d)
	const local = `{"grants":["oa.workspace_analytics"],"appids":["wxA","wxB"]}`
	const mixed = `{"grants":["oa.workspace_analytics","oa.read"],"appids":["wxA","wxB"]}`
	const list = `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_oa_read_sources","arguments":{"view":"distribution","days":7}}}`
	prepare := func(grants, desc string) {
		mockScope(m, grants, 1)
		rows := sqlmock.NewRows([]string{"name", "content"})
		for _, n := range Actions()[oaStats] {
			rows.AddRow("project_"+n, desc)
		}
		m.ExpectQuery("SELECT name,content FROM oa_prompt").WillReturnRows(rows)
	}
	for idx, grants := range []string{local, mixed} {
		desc := []string{"first description", "changed description"}[idx]
		prepare(grants, desc)
		w := statsHTTP(h, list)
		var response struct {
			Result struct {
				Tools []struct{ Name, Description string }
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Result.Tools) != 3 || origins != idx {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		for _, tool := range response.Result.Tools {
			if tool.Description != desc || statTools[tool.Name].domain != oaStats && tool.Name != syncStatus {
				t.Fatal(tool)
			}
		}
	}
	prepare(local, "ok")
	m.ExpectExec("INSERT INTO operation_log").WillReturnResult(sqlmock.NewResult(1, 1))
	w := statsHTTP(h, call)
	var result struct {
		Result struct{ Content []struct{ Text string } }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Result.Content) != 1 {
		t.Fatal(w.Body)
	}
	var r struct {
		Items []analytics.Item
		State string
		Units map[string]string
	}
	if json.Unmarshal([]byte(result.Result.Content[0].Text), &r) != nil || r.State != "partial" || len(r.Items) != 1 || r.Items[0].Values["value"] != 392 || r.Units["value"] != "reads" {
		t.Fatal(w.Body)
	}
	prepare(local, "ok")
	m.ExpectExec("INSERT INTO operation_log").WillReturnError(errors.New("offline"))
	if w = statsHTTP(h, call); !strings.Contains(w.Body.String(), "AUDIT_UNAVAILABLE") || strings.Contains(w.Body.String(), "392") {
		t.Fatal(w.Body)
	}
	for _, tc := range []struct {
		grants string
		role   int
	}{{`{"grants":["oa.read"],"appids":["wxA"]}`, 1}, {mixed, 3}} {
		mockScope(m, tc.grants, tc.role)
		if w = statsHTTP(h, list); w.Code != 503 {
			t.Fatal(w.Code, w.Body)
		}
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestStatisticsProjectSourceWalkthrough(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	store := &project.Store{DB: db}
	d := Services{Analytics: &analytics.Service{Store: &analytics.Repository{DB: db}}}
	a := statsAccess(mpStats, projectFilter)
	a.token.ProjectIDs = []string{"42"}
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: a.token}
	query := func(name, args string) (any, error) {
		t.Helper()
		q, e := a.statRequest(name, []byte(args))
		if e != nil {
			return nil, e
		}
		m.ExpectQuery("SELECT p.id,p.name FROM workspace_project").WithArgs(1, 1, 2, "project.read", 42).WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(42, "A"))
		if q.view == "projects" || q.filter.ProjectID != 42 {
			return d.queryStats(t.Context(), store, i, q)
		}
		m.ExpectQuery("SELECT EXISTS").WithArgs(1, 42, 2).WillReturnRows(sqlmock.NewRows([]string{"allowed"}).AddRow(1))
		m.ExpectQuery("SELECT a.tenant_id,a.appid.*project_authorizer").WithArgs(1, 42).WillReturnRows(sqlmock.NewRows(strings.Fields("tenant appid name kind bound auth funcs verified")).
			AddRow(1, "mp", "app", 2, time.UnixMicro(123), nil, "[18]", false).
			AddRow(1, "hidden", "other", 2, time.UnixMicro(456), nil, "[18]", false))
		end, _ := time.Parse(time.DateOnly, "2026-12-29")
		days := sqlmock.NewRows(strings.Fields("appid kind date payload state msg success updated"))
		for n := range 14 {
			days.AddRow("mp", "sources", end.AddDate(0, 0, -n), `{"state":"ok","groups":{"sources":[{"id":"2","name":"搜索","values":{"count":12}}]}}`, "ok", "", end, end)
		}
		m.ExpectQuery("SELECT appid,kind,stat_date,payload").WithArgs(1, "2026-12-16", "2026-12-29", "sources", "mp", "123").WillReturnRows(days)
		return d.queryStats(t.Context(), store, i, q)
	}
	value, err := query(syncStatus, `{"scope":"mp","view":"projects"}`)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(value)
	if !strings.Contains(string(data), `"items":[{"id":"42","name":"A"}]`) || a.visible("read_file") {
		t.Fatal(string(data))
	}
	for _, tc := range []struct{ args, expect string }{
		{`{"project_id":"42","days":7,"end":"2026-12-29","view":"comparison"}`, `"share_pct":100`},
		{`{"project_id":"42","days":7,"end":"2026-12-29","view":"trend","source":"2"}`, `"previous":84`},
	} {
		v, e := query("get_mp_traffic_sources", tc.args)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(v)
		if !strings.Contains(string(b), tc.expect) || !strings.Contains(string(b), `"value":84`) || strings.Contains(string(b), "hidden") {
			t.Fatal(string(b))
		}
	}
	if _, e := query("get_mp_traffic_sources", `{"project_id":"43","view":"comparison"}`); !errors.Is(e, tenant.ErrForbidden) {
		t.Fatal(e)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
