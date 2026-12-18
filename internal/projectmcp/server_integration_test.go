//go:build integration

package projectmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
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
	settings := platformsetting.NewRepository(db, nil)
	previousOrigin, err := settings.ConsoleURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, "UPDATE platform_setting SET console_url=? WHERE id=-1", previousOrigin) })
	h := New(s, oplog.NewRepository(db, ids), settings.ConsoleURL)
	if _, err := settings.UpdateConsoleURL(ctx, "https://workspace.example"); err != nil {
		t.Fatal(err)
	}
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
	// Interleave a workspace edit and an MCP update based on the previous revision.
	body := "新正文"
	f.Text = &body
	if e := s.SaveNode(ctx, a, p.ID, &f); e != nil {
		t.Fatal(e)
	}
	call("update_file", fmt.Sprintf(`{"project_id":"%d","parent_id":"0","name":"demo.md","kind":"text","version":1,"id":"%d","text":"过期"}`, p.ID, n.ID), true)
	if got := call("read_file", fmt.Sprintf(`{"project_id":"%d","id":"%d"}`, p.ID, n.ID), false); !strings.Contains(got, body) {
		t.Fatal("stale write overwrote body")
	}

	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/upload":
			file, _, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			raw, e := io.ReadAll(file)
			file.Close()
			if e != nil || !bytes.Equal(raw, img.Bytes()) {
				t.Error("original image changed")
			}
			fmt.Fprint(w, `{"code":0,"data":{"val":291}}`)
		case strings.HasPrefix(r.URL.Path, "/read/url/"):
			fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, "http://"+r.Host+"/source")
		case r.URL.Path == "/source":
			w.Write(img.Bytes())
		default:
			t.Error("unexpected GFS path")
		}
	}))
	defer srv.Close()
	s.GFS = func(context.Context) (*gfs.Client, error) {
		return gfs.New(gfs.Config{URL: srv.URL, AppID: "test", AppSecret: "test", PublicReadSecret: "test"})
	}
	raw = call("create_file", fmt.Sprintf(`{"project_id":"%d","parent_id":"0","name":"screen.png","kind":"image","image":"%s"}`, p.ID, base64.StdEncoding.EncodeToString(img.Bytes())), false)
	if e = json.Unmarshal([]byte(raw), &n); e != nil {
		t.Fatal(e)
	}
	raw = call("read_file", fmt.Sprintf(`{"project_id":"%d","id":"%d"}`, p.ID, n.ID), false)
	if e = json.Unmarshal([]byte(raw), &n); e != nil || !bytes.Equal(n.Image, img.Bytes()) {
		t.Fatal("GFS roundtrip", e)
	}
	exec("DELETE FROM tenant_member WHERE tenant_id=977654")
	if _, err := s.Authenticate(ctx, secret); err == nil {
		t.Error("removed user's token still active")
	}
}
