//go:build integration

package projectmcp

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestPersonalMCP(t *testing.T) {
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "project_mcp_token", "project_member", "project_node", "operation_log", "workspace_project")
	s := &project.Store{DB: db, IDs: ids}
	ctx := t.Context()
	exec := func(q string) { testdb.Exec(t, db, q) }
	exec("INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(977654,'project',977651,NOW(),NOW())")
	t.Cleanup(func() {
		for _, table := range []string{"project_node", "project_member"} {
			exec("DELETE FROM " + table + " WHERE project_id IN (SELECT id FROM workspace_project WHERE tenant_id=977654)")
		}
		for _, table := range []string{"workspace_project", "tenant_member", "operation_log"} {
			exec("DELETE FROM " + table + " WHERE tenant_id=977654")
		}
		exec("DELETE FROM project_mcp_token WHERE member_id=977651")
		exec("DELETE FROM tenant WHERE id=977654")
		exec("DELETE FROM account WHERE id=977651")
	})
	exec("INSERT INTO account(id,phone,created_at,updated_at) VALUES(977651,'19900977651',NOW(),NOW())")
	exec("INSERT INTO tenant_member VALUES(977651,977654,977651,1,NOW(),NOW())")
	a := project.Actor{TenantID: 977654, UserID: 977651}
	p := project.Project{Name: "demo"}
	if e := s.Save(ctx, a, &p); e != nil {
		t.Fatal(e)
	}
	k := project.Token{Name: "personal", Write: true, ProjectIDs: []string{fmt.Sprint(p.ID)}}
	secret, e := s.SaveToken(ctx, a, &k)
	if e != nil {
		t.Fatal(e)
	}
	h := New(s, oplog.NewRepository(db, ids), "https://workspace.example")
	call := func(name, args string, fail bool) string {
		t.Helper()
		req := httptest.NewRequest("POST", "https://workspace.example/api/v1/mcp", strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var out struct {
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Result.IsError != fail || len(out.Result.Content) == 0 {
			t.Fatalf("MCP %d %s", w.Code, w.Body)
		}
		return out.Result.Content[0].Text
	}
	if !strings.Contains(call("list_projects", "{}", false), "demo") {
		t.Fatal("missing project")
	}
	call("list_files", `{"project_id":"999999"}`, true)
	raw := call("create_file", fmt.Sprintf(`{"project_id":"%d","parent_id":"0","name":"demo.md","kind":"text","text":"sample"}`, p.ID), false)
	var n project.Node
	if e = json.Unmarshal([]byte(raw), &n); e != nil {
		t.Fatal(e)
	}
	call("update_file", fmt.Sprintf(`{"project_id":"%d","name":"renamed.md","kind":"text","version":1,"id":"%d"}`, p.ID, n.ID), true)
	f, e := s.Read(ctx, a, p.ID, n.ID)
	if e != nil || f.Text == nil || *f.Text != "sample" {
		t.Fatal(f, e)
	}
	var count int
	if e = db.QueryRow(`SELECT COUNT(*) FROM operation_log WHERE tenant_id=977654 AND actor_id=977651 AND detail->>'$.token_name'='personal' AND detail NOT LIKE '%sample%'`).Scan(&count); e != nil || count != 4 {
		t.Fatal(count, e)
	}
}
