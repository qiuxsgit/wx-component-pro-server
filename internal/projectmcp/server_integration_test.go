//go:build integration

package projectmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func personalFixture(t *testing.T) (*project.Store, project.Actor, project.Project) {
	t.Helper()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "project_mcp_token", "mcp_project_grant", "mcp_function_grant", "project_member", "project_node", "operation_log", "workspace_project")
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
		exec("DELETE FROM mcp_project_grant WHERE token_id IN (SELECT id FROM project_mcp_token WHERE member_id=977651)")
		exec("DELETE FROM mcp_function_grant WHERE token_kind='personal' AND token_id IN (SELECT id FROM project_mcp_token WHERE member_id=977651)")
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
	return s, a, p
}
func TestPersonalMCP(t *testing.T) {
	s, a, p := personalFixture(t)
	db, ids, ctx := s.DB, s.IDs, t.Context()
	exec := func(q string) { testdb.Exec(t, db, q) }
	k := project.Token{Name: "personal", Grants: []string{"project.read", "project.edit", "project.delete"}, ProjectIDs: []string{fmt.Sprint(p.ID)}}
	secret, e := s.SaveToken(ctx, a, &k)
	if e != nil {
		t.Fatal(e)
	}
	settings := platformsetting.NewRepository(db, nil)
	previousOrigin, err := settings.ConsoleURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = settings.UpdateConsoleURL(context.Background(), previousOrigin) })
	h := New(s, oplog.NewRepository(db, ids), settings.ProjectMCPOrigin)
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
			_ = file.Close()
			if e != nil || !bytes.Equal(raw, img.Bytes()) {
				t.Error("original image changed")
			}
			_, _ = fmt.Fprint(w, `{"code":0,"data":{"val":291}}`)
		case strings.HasPrefix(r.URL.Path, "/v2/read/url/"):
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, "http://"+r.Host+"/source")
		case r.URL.Path == "/source":
			_, _ = w.Write(img.Bytes())
		default:
			t.Error("unexpected GFS path")
		}
	}))
	defer srv.Close()
	s.Storage = testdb.FileStorage(t, db, srv.URL)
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

type failedAuditCounter struct{}

func (failedAuditCounter) Incr(context.Context, string) (int64, error) {
	return 0, errors.New("audit unavailable")
}

func TestPersonalMCPProfile(t *testing.T) {
	s, a, p := personalFixture(t)
	db, ctx := s.DB, t.Context()
	pid := fmt.Sprint(p.ID)
	newToken := func(name string, write bool) (project.Token, string) {
		t.Helper()
		token := project.Token{Name: name, Grants: []string{"project.read"}, ProjectIDs: []string{pid}}
		if write {
			token.Grants = append(token.Grants, "project.edit")
		}
		key, err := s.SaveToken(ctx, a, &token)
		if err != nil {
			t.Fatal(err)
		}
		return token, key
	}
	_, reader := newToken("reader", false)
	writerToken, writer := newToken("writer", true)
	console := func(context.Context) (string, error) { return "https://workspace.example", nil }
	h := New(s, oplog.NewRepository(db, s.IDs), console)
	send := func(secret, method, params string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "https://workspace.example/api/v1/mcp", strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":%q,"params":%s}`, method, params)))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	const read = "read_project_profile"
	const update = "update_project_profile"
	call := func(secret, name, params string, fail bool) string {
		t.Helper()
		w := send(secret, "tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, params))
		var out struct {
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Result.IsError != fail || len(out.Result.Content) != 1 {
			t.Fatalf("MCP %d %s", w.Code, w.Body)
		}
		return out.Result.Content[0].Text
	}
	if w := send(reader, "tools/list", "{}"); w.Code != 200 || !strings.Contains(w.Body.String(), read) || strings.Contains(w.Body.String(), update) {
		t.Fatal(w.Body)
	}
	const config = "UPDATE oa_prompt SET content=? WHERE name='project_update_project_profile'"
	var original string
	if err := db.QueryRow("SELECT content FROM oa_prompt WHERE name='project_update_project_profile'").Scan(&original); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, config, original) })
	testdb.Exec(t, db, config, "")
	if w := send(writer, "tools/list", "{}"); w.Code != 503 || !strings.Contains(w.Body.String(), "补齐") {
		t.Fatal(w.Code, w.Body)
	}
	testdb.Exec(t, db, config, "配置已更新")
	if w := send(writer, "tools/list", "{}"); w.Code != 200 || !strings.Contains(w.Body.String(), update) || !strings.Contains(w.Body.String(), "配置已更新") {
		t.Fatal(w.Body)
	}
	args := `{"project_id":"` + pid + `"}`
	if got := call(reader, read, args, false); !strings.Contains(got, `"brand_tone":""`) || !strings.Contains(got, `"version":1`) {
		t.Fatal(got)
	}
	if got := call(reader, read, `{"project_id":"99999999"}`, true); got != "FORBIDDEN" {
		t.Fatal(got)
	}
	if got := call(writer, update, `{"project_id":"`+pid+`","version":1,"brand_tone":"机密","name":"bad"}`, true); got != "INVALID_ARGUMENTS" {
		t.Fatal(got)
	}
	if _, err := s.UpdateProfile(ctx, a, p.ID, 1, map[string]string{"brand_tone": "机密", "positioning": "定位", "target_users": "用户"}); err != nil {
		t.Fatal(err)
	}
	if got := call(reader, read, args, false); !strings.Contains(got, "机密") {
		t.Fatal(got)
	}
	change := `{"project_id":"` + pid + `","version":1,"target_users":"","brand_tone":"机密二"}`
	if got := call(writer, update, change, true); got != "VERSION_OR_NAME_CONFLICT" {
		t.Fatal(got)
	}
	if got := call(writer, update, strings.Replace(change, `"version":1`, `"version":2`, 1), false); got != `{"project_id":"`+pid+`","version":3}` {
		t.Fatal(got)
	}
	if got, err := s.ReadProfile(ctx, a, p.ID); err != nil || got.Positioning != "定位" || got.TargetUsers != "" || got.BrandTone != "机密二" {
		t.Fatal(got, err)
	}
	records, total, err := oplog.NewRepository(db, s.IDs).List(ctx, a.TenantID, oplog.Filter{Limit: 10})
	if err != nil || total != 6 {
		t.Fatal(total, err)
	}
	for _, rec := range records {
		detail := fmt.Sprint(rec.Detail)
		if rec.Actor.ID != a.UserID || rec.Detail["source"] != "mcp" || strings.Contains(detail, "机密") || strings.Contains(detail, writer) || strings.Contains(detail, reader) {
			t.Fatal("incorrect audit data")
		}
		if rec.Action == "project.mcp."+update && rec.Result == oplog.ResultSuccess && (rec.Detail["token_id"] != fmt.Sprint(writerToken.ID) || rec.Detail["token_name"] != "writer" || fmt.Sprint(rec.Detail["fields"]) != "[brand_tone target_users]") {
			t.Fatal(rec.Detail)
		}
	}
	// Both tokens race on version 3. Each log must carry the right token and key.
	otherToken, other := newToken("other", true)
	out := make(chan *httptest.ResponseRecorder, 2)
	for key, secret := range map[string]string{"core_features": writer, "selling_points": other} {
		go func() {
			out <- send(secret, "tools/call", fmt.Sprintf(`{"name":%q,"arguments":{"project_id":%q,"version":3,%q:"机密"}}`, update, pid, key))
		}()
	}
	success, conflict := 0, 0
	for range 2 {
		w := <-out
		if strings.Contains(w.Body.String(), `version\":4`) {
			success++
		}
		if strings.Contains(w.Body.String(), "VERSION_OR_NAME_CONFLICT") {
			conflict++
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal(success, conflict)
	}
	records, _, err = oplog.NewRepository(db, s.IDs).List(ctx, a.TenantID, oplog.Filter{Limit: 2})
	if err != nil || len(records) != 2 {
		t.Fatal(err)
	}
	want := map[string]string{fmt.Sprint(writerToken.ID): "[core_features]", fmt.Sprint(otherToken.ID): "[selling_points]"}
	for _, rec := range records {
		id := fmt.Sprint(rec.Detail["token_id"])
		if fmt.Sprint(rec.Detail["fields"]) != want[id] {
			t.Fatal(rec.Detail)
		}
		delete(want, id)
	}
	good := h
	h = New(s, oplog.NewRepository(db, idgen.New(failedAuditCounter{}, 1, 1)), console)
	for name, params := range map[string]string{read: args, update: strings.Replace(change, `"version":1`, `"version":4`, 1)} {
		w := send(writer, "tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, params))
		if !strings.Contains(w.Body.String(), "AUDIT_UNAVAILABLE") || strings.Contains(w.Body.String(), "机密") {
			t.Fatal(w.Body)
		}
	}
	h = good
	if got, err := s.ReadProfile(ctx, a, p.ID); err != nil || got.Version != 4 {
		t.Fatal(got, err)
	}
	testdb.Exec(t, db, "UPDATE tenant_member SET role=3 WHERE id=977651")
	// 降级后重新按成员权限注册工具，旧客户端即使记住名称也不能继续调用。
	if w := send(writer, "tools/list", "{}"); w.Code != 200 || !strings.Contains(w.Body.String(), `"tools":`) ||
		strings.Contains(w.Body.String(), read) || strings.Contains(w.Body.String(), update) {
		t.Fatal(w.Code, w.Body)
	}
	for name, params := range map[string]string{read: args, update: strings.Replace(change, `"version":1`, `"version":4`, 1)} {
		w := send(writer, "tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, params))
		var out struct {
			Error struct {
				Code    int
				Message string
			}
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Error.Code != -32602 || out.Error.Message != fmt.Sprintf("unknown tool %q", name) {
			t.Fatalf("降级后调用 %s: %d %s", name, w.Code, w.Body)
		}
	}
	if err := s.Revoke(ctx, a, writerToken.ID); err != nil {
		t.Fatal(err)
	}
	if w := send(writer, "tools/list", "{}"); w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestScopedKeyPatch(t *testing.T) {
	s, actor, _ := personalFixture(t)
	ctx, db := t.Context(), s.DB
	exec := func(q string, args ...any) { t.Helper(); testdb.Exec(t, db, q, args...) }
	t.Cleanup(func() {
		exec("UPDATE access_key_policy_state SET enabled=0 WHERE id=-1")
		exec("DELETE FROM access_key_policy_binding WHERE key_id=977654")
		for _, table := range []string{"tenant_access_key", "access_key_policy", "authorizer"} {
			exec("DELETE FROM " + table + " WHERE tenant_id=977654")
		}
	})
	exec(`INSERT INTO authorizer(id,appid,tenant_id,account_type,auth_status,tenant_bound_at,created_at,updated_at) VALUES
    (-977651,'wxA',977654,2,1,NOW(),NOW(),NOW()),(-977652,'wxB',977654,2,1,NOW(),NOW(),NOW())`)
	const doc = `{"Version":"1","Statement":[{"Effect":"Deny","Action":["wechat:GetAccessToken"]}]}`
	exec(`INSERT INTO access_key_policy(id,tenant_id,code,name,kind,document) VALUES
    (-977651,977654,'Shared','test','custom',?),(-977652,977654,'PrivateDeny','other','custom',?),(-977653,977654,'LocalTarget','test','custom',?)`, doc, doc, `{"Version":"1","Statement":[{"Effect":"Allow","Action":["mp:MessageTarget"]}]}`)
	exec(`INSERT INTO tenant_access_key(id,tenant_id,name,access_key,secret_enc,created_at,updated_at) VALUES(977654,977654,'key','invisible-ak','invisible-secret',NOW(),NOW())`)
	exec(`INSERT INTO access_key_policy_binding(id,key_id,policy_id,authorizer_appid) VALUES
    (-977651,977654,-977651,'wxA'),(-977652,977654,-977651,'wxB'),(-977653,977654,-977652,'wxB'),(-977654,977654,-977653,'wxA')`)
	issue := func(name string, write bool) (project.Token, string) {
		t.Helper()
		token := project.Token{Name: name, Grants: []string{"key.read"}, AppIDs: []string{"wxA"}}
		if write {
			token.Grants = append(token.Grants, "key.bind", "key.policy")
		}
		secret, err := s.SaveToken(ctx, actor, &token)
		if err != nil {
			t.Fatal(err)
		}
		return token, secret
	}
	_, reader := issue("read", false)
	token, writer := issue("write", true)
	_, other := issue("another", true)
	d := Services{Cache: cache.NewLocal(), Origins: testOrigins}
	logs := oplog.NewRepository(db, s.IDs)
	h := New(s, logs, func(context.Context) (string, error) { return "https://workspace.example", nil }, d)
	send := func(secret, method, params string) string {
		t.Helper()
		r := httptest.NewRequest("POST", "https://workspace.example/api/v1/mcp", strings.NewReader(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		text := w.Body.String()
		if w.Code != 200 || strings.Contains(text, "wxB") || strings.Contains(text, "invisible-") {
			t.Fatalf("unsafe response or HTTP %d: %s", w.Code, text)
		}
		return text
	}
	call := func(secret, name, args, wantErr string) string {
		t.Helper()
		raw := send(secret, "tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, name, args))
		var out struct {
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if json.Unmarshal([]byte(raw), &out) != nil || len(out.Result.Content) != 1 || out.Result.IsError != (wantErr != "") || wantErr != "" && out.Result.Content[0].Text != wantErr {
			t.Fatalf("%s want error %q got %s", name, wantErr, raw)
		}
		return out.Result.Content[0].Text
	}
	if list := send(writer, "tools/list", "{}"); strings.Contains(list, `"name":"patch_key_bindings"`) {
		t.Fatal("policy tools visible before activation")
	}
	exec("UPDATE access_key_policy_state SET enabled=1 WHERE id=-1")
	if list := send(reader, "tools/list", "{}"); !strings.Contains(list, `"name":"preview_key_change"`) || strings.Contains(list, `"name":"patch_key_bindings"`) {
		t.Fatal(list)
	}
	if got := call(reader, "list_key_policies", "{}", ""); !strings.Contains(got, `"actions"`) || strings.Contains(got, `"bindings"`) {
		t.Fatal(got)
	}
	if got := call(reader, "list_access_keys", "{}", ""); !strings.Contains(got, "wxA") || strings.Contains(got, "PrivateDeny") {
		t.Fatal(got)
	}
	if got := call(reader, "get_key_permissions", `{"key_id":"977654"}`, ""); !strings.Contains(got, `"denied_by":{"wechat:GetAccessToken":["Shared"]}`) || strings.Contains(got, "PrivateDeny") {
		t.Fatal(got)
	}
	for _, args := range []string{`{"key_id":"1","key_id":"977654"}`, `{"key_id":"977654","extra":true}`} {
		t.Run(args, func(t *testing.T) {
			i, err := s.Authenticate(ctx, reader)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.keyOperation(ctx, s, i, access{}, "get_key_permissions", json.RawMessage(args)); !errors.Is(err, project.ErrInput) {
				t.Errorf("invalid key arguments accepted: %v", err)
			}
		})
	}
	const patch = "patch_key_bindings"
	const remove = `{"key_id":"977654","version":1,"add":[],"remove":[{"policy_code":"Shared","appids":["wxA"]}]}`
	const mixed = `{"key_id":"977654","version":1,"add":[{"policy_code":"TokenAccess","appids":["wxA"]}],"remove":[{"policy_code":"Shared","appids":["wxB"]}]}`
	const shared = `{"code":"Shared","name":"renamed","version":1,"document":` + doc + `}`
	call(reader, "preview_key_change", remove, "")
	call(reader, "preview_key_change", shared, "FORBIDDEN")
	call(writer, "update_key_policy", shared, "FORBIDDEN")
	call(writer, patch, mixed, "FORBIDDEN")
	call(writer, patch, `{"key_id":"977654","version":1,"bindings":[]}`, "INVALID_ARGUMENTS")
	call(writer, patch, `{"action":"approve",`+remove[1:], "INVALID_ARGUMENTS")
	call(writer, patch, `{"mode":"replace",`+remove[1:], "INVALID_ARGUMENTS")
	call(writer, patch, `{"preview_version":"fake",`+remove[1:], "INVALID_ARGUMENTS")
	call(writer, patch, strings.Replace(remove, `"wxA"]`, `"wxA"],"extra":true`, 1), "INVALID_ARGUMENTS")
	check := func(version, count int) {
		t.Helper()
		var v, n, b int
		if err := db.QueryRow(`SELECT version,(SELECT COUNT(*) FROM access_key_policy_binding WHERE key_id=977654),(SELECT COUNT(*) FROM access_key_policy_binding WHERE id=-977652 AND authorizer_appid='wxB') FROM tenant_access_key WHERE id=977654`).Scan(&v, &n, &b); err != nil || v != version || n != count || b != 1 {
			t.Fatal(v, n, b, err)
		}
	}
	check(1, 4)
	if got := call(writer, patch, remove, ""); !strings.Contains(got, `"version":2`) {
		t.Fatal(got)
	}
	check(2, 3)
	call(writer, patch, remove, "VERSION_OR_NAME_CONFLICT")
	const add = `{"key_id":"977654","version":2,"add":[{"policy_code":"TokenAccess","appids":["wxA"]}],"remove":[]}`
	pending := func() string {
		t.Helper()
		var link confirmationLink
		got := call(writer, patch, add, "")
		if json.Unmarshal([]byte(got), &link) != nil || link.State != "confirmation_required" || len(link.ID) != 26 {
			t.Fatal(got)
		}
		return link.ID
	}
	result := func(secret, id, wantErr string) string {
		return call(secret, "get_mcp_operation_result", `{"request_id":"`+id+`"}`, wantErr)
	}
	exec("UPDATE tenant_access_key SET expires_at='2001-01-01' WHERE id=977654")
	pending()
	check(2, 3)
	exec("UPDATE tenant_access_key SET expires_at=NULL WHERE id=977654")
	first := pending()
	check(2, 3)
	result(other, first, "FORBIDDEN")
	p, err := d.Pending(ctx, s, actor, first, false)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(p.Preview()); strings.Contains(string(b), "wxB") || !strings.Contains(string(b), "wechat:GetAccessToken") {
		t.Fatal(string(b))
	}
	exec("UPDATE authorizer SET tenant_bound_at=DATE_ADD(tenant_bound_at,INTERVAL 1 SECOND) WHERE appid='wxA'")
	if _, err := d.Pending(ctx, s, actor, first, true); err == nil {
		t.Fatal("rebound account confirmed")
	}
	first = pending()
	exec("UPDATE access_key_policy SET version=version+1 WHERE id=-977653")
	if _, err := d.Pending(ctx, s, actor, first, true); err == nil {
		t.Fatal("changed policy confirmed")
	}
	first = pending()
	p, err = d.Pending(ctx, s, actor, first, true)
	if err != nil {
		t.Fatal(err)
	}
	exec("UPDATE access_key_policy SET version=version+1 WHERE id=-977653")
	if _, err := d.ExecuteConfirmed(ctx, s, p, "changed"); !errors.Is(err, tenant.ErrKeyPolicyConflict) {
		t.Fatal("write after policy change", err)
	}
	check(2, 3)
	first = pending()
	stale := pending()
	p, err = d.Pending(ctx, s, actor, first, true)
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.ExecuteConfirmed(ctx, s, p, "request")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Record(ctx, first, p, "completed", out); err != nil {
		t.Fatal(err)
	}
	check(3, 4)
	if _, err := d.Pending(ctx, s, actor, stale, true); err == nil {
		t.Fatal("stale key confirmed")
	}
	if got := result(writer, first, ""); !strings.Contains(got, "completed") || strings.Contains(got, "wxA") {
		t.Fatal("missing receipt")
	}
	result(other, first, "FORBIDDEN")
	exec("UPDATE authorizer SET tenant_bound_at=DATE_ADD(tenant_bound_at,INTERVAL 1 SECOND) WHERE appid='wxA'")
	result(writer, first, "FORBIDDEN")
	call(writer, "create_key_policy", `{"code":"Local","name":"local","document":`+doc+`}`, "")
	call(writer, "update_key_policy", `{"code":"Local","name":"new","version":1,"document":`+doc+`}`, "")
	call(writer, patch, `{"key_id":"977654","version":3,"add":[{"policy_code":"Local","appids":["wxA"]}],"remove":[]}`, "")
	exec("UPDATE authorizer SET auth_status=0,unauthorized_at=NOW(6) WHERE appid='wxA'")
	requestRestore := func() string {
		t.Helper()
		var link confirmationLink
		raw := call(writer, patch, `{"key_id":"977654","version":4,"add":[],"remove":[{"policy_code":"Local","appids":["wxA"]}]}`, "")
		if json.Unmarshal([]byte(raw), &link) != nil || link.State != "confirmation_required" {
			t.Fatal(raw)
		}
		return link.ID
	}
	restoreID := requestRestore()
	p, err = d.Pending(ctx, s, actor, restoreID, false)
	if err != nil {
		t.Fatal(err)
	}
	check(4, 5)
	if b, _ := json.Marshal(p.Preview()); !strings.Contains(string(b), `"unavailable":["mp:MessageTarget","wechat:GetAccessToken"]`) || !strings.Contains(string(b), `"restored":["wechat:GetAccessToken"]`) {
		t.Fatal(string(b))
	}
	exec("UPDATE authorizer SET auth_status=1,tenant_bound_at=NOW(6) WHERE appid='wxA'")
	if _, err := d.Pending(ctx, s, actor, restoreID, true); err == nil {
		t.Fatal("stale confirmation accepted after reauthorization")
	}
	restoreID = requestRestore()
	p, err = d.Pending(ctx, s, actor, restoreID, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, actor, token.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pending(ctx, s, actor, restoreID, true); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := d.ExecuteConfirmed(ctx, s, p, "after-revoke"); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal(err)
	}
	check(4, 5)
	records, _, err := logs.List(ctx, actor.TenantID, oplog.Filter{Limit: 50})
	if err != nil || len(records) == 0 {
		t.Fatal(err)
	}
	audited := false
	for _, r := range records {
		if change, ok := r.Detail["change"]; ok {
			if r.Result != oplog.ResultSuccess || strings.Contains(fmt.Sprint(change), "document") {
				t.Fatal("invalid mutation audit")
			}
			if r.Action == "mcp.patch_key_bindings" && strings.Contains(fmt.Sprint(change), "Shared") && strings.Contains(fmt.Sprint(change), "wxA") {
				audited = true
			}
		}
		if r.Target.AppID == "wxB" || strings.Contains(fmt.Sprint(r.Detail), "wxB") || strings.Contains(fmt.Sprint(r.Detail), "invisible-") {
			t.Fatal("audit contains hidden data")
		}
	}
	if !audited {
		t.Fatal("missing scoped change audit")
	}
}
