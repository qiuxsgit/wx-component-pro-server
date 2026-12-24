//go:build integration

package userapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func TestProjectProfileAPI(t *testing.T) {
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "operation_log", "project_mcp_token", "mcp_project_grant", "mcp_function_grant")
	exec := func(q string) { testdb.Exec(t, db, q) }
	exec("INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(979654,'profile',979651,NOW(),NOW())")
	t.Cleanup(func() {
		exec("DELETE FROM mcp_project_grant WHERE token_id IN (SELECT id FROM project_mcp_token WHERE member_id=979651)")
		exec("DELETE FROM mcp_function_grant WHERE token_kind='personal' AND token_id IN (SELECT id FROM project_mcp_token WHERE member_id=979651)")
		exec("DELETE FROM project_mcp_token WHERE member_id=979651")
		for _, table := range []string{"workspace_project", "operation_log", "tenant_member"} {
			exec("DELETE FROM " + table + " WHERE tenant_id=979654")
		}
		exec("DELETE FROM tenant WHERE id=979654")
		exec("DELETE FROM account WHERE id=979651")
	})
	exec("INSERT INTO account(id,phone,created_at,updated_at) VALUES(979651,'19900979651',NOW(),NOW())")
	exec("INSERT INTO tenant_member VALUES(979651,979654,979651,1,NOW(),NOW())")
	exec("INSERT INTO workspace_project(id,tenant_id,name,description,creator_id,created_at,updated_at) VALUES(9007199254740993,979654,'项目','简介',979651,NOW(),NOW())")
	sessions := usersession.NewStore(cache.NewLocal())
	sid, err := sessions.Create(t.Context(), 979651, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	s := &project.Store{DB: db, IDs: ids}
	logs := oplog.NewRepository(db, ids)
	r := gin.New()
	api := userapi.New(userapi.Deps{Accounts: account.NewRepository(db, ids), Sessions: sessions, Management: tenant.NewRepository(db, ids), Oplog: logs, Projects: s})
	api.Register(r.Group("/api/v1"))
	const base = "/api/v1/tenants/979654/projects"
	const path = base + "/9007199254740993/profile"
	call := func(method, url, body, header string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Workspace-Request", header)
		req.AddCookie(&http.Cookie{Name: usersession.CookieName, Value: sid})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out struct {
			Code int
			Data json.RawMessage
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Code != want {
			t.Fatalf("want %d got %d %s", want, w.Code, w.Body)
		}
		return string(out.Data)
	}
	get := func() string { return call("GET", path, "", "", 200) }
	var empty map[string]any
	if err := json.Unmarshal([]byte(get()), &empty); err != nil || len(empty) != 8 || empty["project_id"] != "9007199254740993" || empty["version"] != float64(1) {
		t.Fatal(empty, err)
	}
	for _, key := range project.ProfileFields {
		if empty[key] != "" {
			t.Fatal(key, empty)
		}
	}
	const update = `{"version":1,"positioning":"私密内容","brand_tone":"朴素"}`
	call("PUT", path, update, "", 400)
	for _, body := range []string{`{"version":1}`, `{"version":1,"name":"私密内容"}`, `{"version":1,"brand_tone":null}`, `{"version":1,"brand_tone":""}{}`, strings.Repeat(" ", 1<<20) + update} {
		call("PUT", path, body, "1", 400)
	}
	if data := call("PUT", path, update, "1", 200); data != `{"project_id":"9007199254740993","version":2}` {
		t.Fatal(data)
	}
	call("PUT", path, update, "1", 409)
	if data := call("GET", base, "", "", 200); strings.Contains(data, "私密内容") || !strings.Contains(data, `"version":2`) {
		t.Fatal(data)
	}
	call("PUT", path, `{"version":2,"brand_tone":""}`, "1", 200)
	if data := get(); !strings.Contains(data, `"positioning":"私密内容"`) || !strings.Contains(data, `"brand_tone":""`) {
		t.Fatal(data)
	}
	var count int
	err = db.QueryRow(`SELECT COUNT(*) FROM operation_log WHERE tenant_id=979654 AND actor_id=979651 AND action='project.profile.update'
 AND detail->>'$.project_id'='9007199254740993' AND detail LIKE '%brand_tone%' AND detail NOT LIKE '%私密内容%'`).Scan(&count)
	if err != nil || count != 3 {
		t.Fatal(count, err)
	}
	// Exercise the two public entry points, including a stale write in each direction.
	key, err := s.SaveToken(t.Context(), project.Actor{TenantID: 979654, UserID: 979651}, &project.Token{Name: "profile", All: true, Grants: []string{"project.read", "project.edit"}})
	if err != nil {
		t.Fatal(err)
	}
	mcp := projectmcp.New(s, logs, func(context.Context) (string, error) { return "https://workspace.example", nil })
	tool := func(name, fields string) string {
		t.Helper()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":{"project_id":"9007199254740993"%s}}}`, name, fields)
		req := httptest.NewRequest("POST", "https://workspace.example/api/v1/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		mcp.ServeHTTP(w, req)
		var out struct {
			Result struct{ Content []struct{ Text string } }
		}
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Result.Content) != 1 {
			t.Fatal(w.Body)
		}
		return out.Result.Content[0].Text
	}
	if data := tool("read_project_profile", ""); !strings.Contains(data, `"positioning":"私密内容"`) {
		t.Fatal(data)
	}
	if data := tool("update_project_profile", `,"version":2,"positioning":"旧档案"`); data != "VERSION_OR_NAME_CONFLICT" {
		t.Fatal(data)
	}
	if data := tool("update_project_profile", `,"version":3,"positioning":"","brand_tone":"自然"`); !strings.Contains(data, `"version":4`) {
		t.Fatal(data)
	}
	call("PUT", path, `{"version":3,"brand_tone":"旧档案"}`, "1", 409)
	if data := get(); !strings.Contains(data, `"positioning":""`) || !strings.Contains(data, `"brand_tone":"自然"`) {
		t.Fatal(data)
	}
}
