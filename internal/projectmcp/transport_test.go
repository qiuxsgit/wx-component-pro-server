package projectmcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
)

func mockScope(m sqlmock.Sqlmock, grants string, role int) {
	var scope struct{ Grants, AppIDs []string }
	if err := json.Unmarshal([]byte(grants), &scope); err != nil {
		panic(err)
	}
	m.ExpectBegin()
	m.ExpectQuery("SELECT m.tenant_id,m.account_id,a.phone,k.id").WillReturnRows(sqlmock.NewRows(strings.Fields("tenant_id account_id phone id name version")).AddRow(1, 2, "13800001234", 3, "test", 4))
	features := sqlmock.NewRows([]string{"id", "key"})
	for _, key := range scope.Grants {
		features.AddRow(3, key)
	}
	resources := sqlmock.NewRows([]string{"id", "type", "key"})
	for _, app := range scope.AppIDs {
		resources.AddRow(3, "authorizer", app)
	}
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("personal", 3).WillReturnRows(features)
	m.ExpectQuery("SELECT token_id,resource_type,resource_key FROM mcp_project_grant").WithArgs(3).WillReturnRows(resources)
	m.ExpectCommit()
	m.ExpectQuery("SELECT m.tenant_id, m.account_id").WillReturnRows(sqlmock.NewRows(strings.Fields("tenant_id account_id phone role created_at")).AddRow(1, 2, "13800001234", role, time.Now()))
	if role != 1 {
		m.ExpectQuery("SELECT permission_key").WillReturnRows(sqlmock.NewRows([]string{"permission_key"}))
	}
	if strings.Contains(grants, "wxA") {
		m.ExpectQuery("SELECT a.appid,a.nick_name").WillReturnRows(sqlmock.NewRows(strings.Fields("appid nick_name kind status funcs service verified bound")).AddRow("wxA", "A", 1, 1, "[11]", true, true, time.UnixMicro(5)).AddRow("wxB", "B", 1, 1, "[7]", true, true, time.UnixMicro(6)).AddRow("notGranted", "C", 1, 1, "[11]", true, true, time.UnixMicro(7)))
	}
}
func TestPersonalRegistrationChangesOnEachRequest(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	h := New(&project.Store{DB: db}, nil, func(context.Context) (string, error) { return "https://workspace.example", nil }, Services{OA: &oaclient.Client{}, Origins: testOrigins})
	const grants = `{"grants":["oa.read","oa.edit","oa.push"],"appids":["wxA","wxB"]}`
	for _, tc := range []struct {
		scope string
		role  int
		count int
	}{{grants, 1, 7}, {grants, 3, 5}, {`{"grants":[]}`, 1, 0}} {
		mockScope(m, tc.scope, tc.role)
		rows := sqlmock.NewRows([]string{"name", "content"})
		for _, g := range []string{"oa.read", "oa.edit", "oa.push"} {
			for _, n := range actions[g] {
				rows.AddRow("project_"+n, n)
			}
		}
		if tc.count > 0 {
			m.ExpectQuery("SELECT name,content FROM oa_prompt").WillReturnRows(rows)
		}
		req := httptest.NewRequest("POST", "https://workspace.example/api/v1/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`))
		req.Header.Set("Authorization", "Bearer wxcp_project_sample")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var response struct {
			Result struct {
				Tools []struct {
					Name        string
					InputSchema struct {
						Properties map[string]struct{ Enum []string }
					}
				}
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Result.Tools == nil || len(response.Result.Tools) != tc.count {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		for _, tool := range response.Result.Tools {
			if tool.Name == "push_platform_draft" && strings.Join(tool.InputSchema.Properties["appid"].Enum, ",") != "wxA" {
				t.Errorf("invalid app list %v", tool)
			}
		}
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
func testOrigins(context.Context) (platformsetting.ConsoleOrigins, error) {
	return platformsetting.ConsoleOrigins{Console: "https://console.example.com", OA: "https://oa.example.com"}, nil
}

func TestPushApprovalIsSingleUse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/oa/mcp" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected endpoint or bearer")
		}
		_, _ = w.Write([]byte(`{"data":{"revision":"2","articles":[{"title":"example","status":"added"}]}}`))
	}))
	defer server.Close()
	client, err := oaclient.New(server.URL, "ak_test", strings.Repeat("a", 32))
	if err != nil {
		t.Fatal(err)
	}
	d := Services{OA: client, Cache: cache.NewLocal(), Origins: testOrigins}
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: project.Token{ID: 3, Version: 4}}
	payload, err := d.oaCall(t.Context(), i, target{AppID: "wxA", Binding: "5"}, "push_platform_draft", json.RawMessage(`{}`), arguments{DraftID: "10", Revision: "2"}, "test")
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(payload.(map[string]any)["confirm_url"].(string))
	if err != nil || link.Path != "/tenants/1/authorizers/wxA/editor" || link.Query().Get("mcp_revision") != "2" {
		t.Fatal(link, err)
	}
	ticket := link.Query().Get("mcp_push")
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mockScope(m, `{"grants":["oa.read","oa.push"],"appids":["wxA"]}`, 1)
	confirm := func() error {
		return ConfirmPush(t.Context(), &project.Store{DB: db}, d.Cache, i.Actor, "wxA", "5", ticket, "10", "2")
	}
	if err = confirm(); err != nil {
		t.Fatal(err)
	}
	if confirm() == nil {
		t.Fatal("replay accepted")
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestProjectRegistrationDoesNotReadMemberAndAccountLists(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	m.ExpectQuery("SELECT m.tenant_id, m.account_id").WillReturnRows(sqlmock.NewRows(strings.Fields("tenant_id account_id phone role created_at")).AddRow(1, 2, "13800001234", 1, time.Now()))
	m.ExpectQuery("SELECT p.id FROM workspace_project").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(101).AddRow(202))
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: project.Token{Grants: []string{"project.read"}, ProjectIDs: []string{"202"}}}
	a, err := loadAccess(t.Context(), &project.Store{DB: db}, i, false)
	if err != nil || !a.visible("list_projects") {
		t.Fatal(err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAllAppIDsFollowsCurrentMemberAssignments(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := &project.Store{DB: db}
	i := project.Identity{Actor: project.Actor{TenantID: 1, UserID: 2}, Token: project.Token{Grants: []string{"oa.read", "oa.edit", "mp.read"}, AllAppIDs: true}}
	for _, apps := range [][]string{{"wxA"}, {"wxA", "wxB"}, {"wxB"}, nil} {
		m.ExpectQuery("SELECT m.tenant_id, m.account_id").WillReturnRows(sqlmock.NewRows(strings.Fields("tenant_id account_id phone role created_at")).AddRow(1, 2, "13800001234", 3, time.Now()))
		m.ExpectQuery("SELECT permission_key").WillReturnRows(sqlmock.NewRows([]string{"key"}))
		rows := sqlmock.NewRows(strings.Fields("appid nick_name kind status funcs service verified bound"))
		for _, id := range apps {
			rows.AddRow(id, id, 1, 1, "[11]", true, true, time.UnixMicro(5))
		}
		m.ExpectQuery("SELECT a.appid,.*member_authorizer").WithArgs(1, 3, 2).WillReturnRows(rows)
		a, err := loadAccess(t.Context(), s, i, true)
		if err != nil || len(a.accounts) != len(apps) || a.visible("get_platform_draft") != (len(apps) > 0) || a.visible("update_platform_article") || a.visible("list_mp_versions") {
			t.Fatal(apps, a, err)
		}
		for _, id := range []string{"wxA", "wxB", "other"} {
			acct, _ := a.account(id)
			if a.allowed("get_platform_draft", acct) != slices.Contains(apps, id) {
				t.Fatal("unexpected account", id, apps)
			}
		}
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
