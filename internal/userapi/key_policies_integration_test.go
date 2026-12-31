//go:build integration

package userapi

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type policyFixture struct {
	db       *sql.DB
	repo     *tenant.Repository
	call     func(method, path, body string, want int) string
	uid      int64
	projects *project.Store
	mcp      http.Handler
	logs     *memoryLog
}

const (
	policies    = "/access-key-policies"
	keysPath    = "/access-keys"
	previewPath = keysPath + "/preview"
	denyDoc     = `{"Version":"1","Statement":[{"Effect":"Deny","Action":["wechat:GetAccessToken"]}]}`
	denyFields  = `"name":"拒绝","document":` + denyDoc
	grantA      = `{"policy_code":"TokenAccess","appids":["wxA"]}`
	denyA       = `{"policy_code":"NoToken","appids":["wxA"]}`
)

func newPolicyFixture(t *testing.T) policyFixture {
	t.Helper()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "tenant_access_key", "access_key_policy", "access_key_policy_binding", "project_mcp_token", "mcp_project_grant", "mcp_function_grant", "operation_log")
	repo := tenant.NewRepository(db, ids)
	f := newFixture(t)
	sid := f.loginSMS(t)
	uid := f.accounts.row.ID
	exec := func(q string, args ...any) { t.Helper(); testdb.Exec(t, db, q, args...) }
	t.Cleanup(func() {
		exec("UPDATE access_key_policy_state SET enabled=0 WHERE id=-1")
		exec("DELETE FROM access_key_policy_binding WHERE key_id IN (SELECT id FROM tenant_access_key WHERE tenant_id=940982)")
		for _, table := range []string{"tenant_access_key", "access_key_policy", "tenant_member"} {
			exec("DELETE FROM " + table + " WHERE tenant_id=940982")
		}
		exec("DELETE FROM account WHERE id=?", uid)
		exec("DELETE FROM authorizer WHERE id IN (-982,-983,-984)")
		exec("DELETE FROM tenant WHERE id=940982")
	})
	exec("INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(940982,'keys',?,NOW(),NOW())", uid)
	exec("INSERT INTO account(id,phone,created_at,updated_at) VALUES(?,'19900400982',NOW(),NOW())", uid)
	exec("INSERT INTO tenant_member VALUES(-982,940982,?,1,NOW(),NOW())", uid)
	exec(`INSERT INTO authorizer(id,appid,tenant_id,account_type,auth_status,tenant_bound_at,created_at,updated_at)
	VALUES (-982,'wxA',940982,2,1,NOW(),NOW(),NOW()),(-983,'wxB',940982,2,1,NOW(),NOW(),NOW()),(-984,'other',940983,2,1,NOW(),NOW(),NOW())`)
	exec("UPDATE access_key_policy_state SET enabled=1 WHERE id=-1")
	f.router = gin.New()
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	projects := &project.Store{DB: db, IDs: ids}
	mcp := projectmcp.Services{Cache: f.cache, Origins: func(context.Context) (platformsetting.ConsoleOrigins, error) {
		return platformsetting.ConsoleOrigins{Console: "https://workspace.example"}, nil
	}}
	handler := projectmcp.New(projects, oplog.NewRepository(db, ids), func(context.Context) (string, error) { return "https://workspace.example", nil }, mcp)
	New(Deps{Projects: projects, MCP: mcp, KeyBox: box, Cache: f.cache, Accounts: f.accounts, Sessions: usersession.NewStore(f.cache), Management: repo, AccessKeys: repo, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	call := func(method, path, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/tenants/940982"+path, strings.NewReader(body))
		req.AddCookie(sid)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Workspace-Request", "1")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != want {
			t.Fatalf("%s %s want %d got HTTP %d code %d", method, path, want, w.Code, res.Code)
		}
		return string(res.Data)
	}
	return policyFixture{db, repo, call, uid, projects, handler, f.logs}
}

func (f policyFixture) preview(t *testing.T, selector, fields string) (string, string) {
	t.Helper()
	data := f.call("POST", previewPath, "{"+selector+","+fields+"}", 200)
	var p struct {
		Version string `json:"preview_version"`
	}
	if json.Unmarshal([]byte(data), &p) != nil || p.Version == "" {
		t.Fatal("missing preview version")
	}
	return "{" + fields + `,"preview_version":"` + p.Version + `"}`, data
}

func (f policyFixture) create(t *testing.T, bindings string) string {
	t.Helper()
	fields := `"name":"订单","expires_at":null,"bindings":[` + bindings + "]"
	body, _ := f.preview(t, `"mode":"create"`, fields)
	client, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data := f.call("POST", keysPath, `{"client_public_key":"`+base64.StdEncoding.EncodeToString(client.PublicKey().Bytes())+`",`+body[1:], 201)
	var k struct {
		ID     string
		AK     string `json:"access_key"`
		Public []byte `json:"server_public_key"`
	}
	if json.Unmarshal([]byte(data), &k) != nil || k.ID == "" || k.AK == "" || len(k.Public) == 0 || strings.Contains(data, "secret") {
		t.Fatal("invalid issuance")
	}
	return k.ID
}

func TestExpiredKeyBindingRemoval(t *testing.T) {
	f := newPolicyFixture(t)
	id := f.create(t, grantA+`,{"policy_code":"MessageTarget","appids":["wxB"]}`)
	expired := time.Date(2020, 1, 2, 3, 4, 5, 123456000, time.Local)
	testdb.Exec(t, f.db, "UPDATE tenant_access_key SET expires_at=? WHERE id=?", expired, id)
	mode := `"mode":"replace","key_id":"` + id + `"`
	fields := `"version":1,"name":"订单","bindings":[` + grantA + `],"expires_at":"`
	f.call("POST", previewPath, "{"+mode+","+fields+`2020-01-01T00:00:00Z"}`, 400)
	body, _ := f.preview(t, mode, fields+expired.Format(time.RFC3339Nano)+`"`)
	f.call("PUT", keysPath+"/"+id, body, 200)
	var got time.Time
	var count int
	err := f.db.QueryRow("SELECT expires_at,(SELECT COUNT(*) FROM access_key_policy_binding WHERE key_id=?) FROM tenant_access_key WHERE id=?", id, id).Scan(&got, &count)
	if err != nil || !got.Equal(expired) || count != 1 {
		t.Fatalf("expiry=%v bindings=%d err=%v", got, count, err)
	}
}

func TestKeyPolicyManagement(t *testing.T) {
	f := newPolicyFixture(t)
	if !strings.Contains(f.call("GET", policies, "", 200), `"account_types"`) {
		t.Fatal("missing action catalog")
	}
	for _, code := range []string{".", "..", "invalid/path"} {
		f.call("POST", policies, `{"code":"`+code+`",`+denyFields+"}", 400)
	}
	f.call("POST", policies, `{"code":"tokEnAccess",`+denyFields+"}", 409)
	f.call("POST", policies, `{"code":"NoToken",`+denyFields+"}", 201)
	f.call("POST", policies, `{"code":"notoken",`+denyFields+"}", 409)
	f.call("POST", policies, `{"code":"dup",`+strings.Replace(denyFields, `"Version"`, `"Version":"2","Version"`, 1)+"}", 400)
	f.call("PUT", policies+"/NoToken", `{"version":1,"code":"Other",`+denyFields+"}", 400)
	f.call("GET", policies+"/notoken", "", 404)
	f.call("POST", previewPath, `{"mode":"policy","policy_code":"TokenAccess","version":1,`+denyFields+"}", 403)
	f.call("POST", keysPath, `{"name":"old","appids":["wxA"]}`, 400)
	f.call("POST", previewPath, `{"mode":"create","name":"x","bindings":[`+strings.Replace(grantA, "wxA", "other", 1)+"]}", 400)
	f.preview(t, `"mode":"create"`, `"name":"订单","bindings":[`+grantA+"]")
	if !strings.Contains(f.call("GET", keysPath, "", 200), `"items":[]`) {
		t.Fatal("preview wrote a key")
	}
	id := f.create(t, grantA+","+denyA)
	if !strings.Contains(f.call("GET", policies+"/NoToken", "", 200), `"appids":["wxA"]`) {
		t.Fatal("missing linked key")
	}
	fields := `"version":1,"name":"改名","document":` + strings.Replace(denyDoc, "Deny", "Allow", 1)
	change, data := f.preview(t, `"mode":"policy","policy_code":"NoToken"`, fields)
	if !strings.Contains(data, `"restored":["wechat:GetAccessToken"]`) {
		t.Fatal(data)
	}
	f.create(t, denyA)
	f.call("PUT", policies+"/NoToken", change, 409)
	change, _ = f.preview(t, `"mode":"policy","policy_code":"NoToken"`, fields)
	f.call("PUT", policies+"/NoToken", change, 200)
	first := `"mode":"replace","key_id":"` + id + `"`
	stale, duplicate := f.preview(t, first, `"version":1,"name":"删重复","bindings":[`+grantA+"]")
	if !strings.Contains(duplicate, `"removed":[]`) {
		t.Fatal("duplicate allow falsely removed")
	}
	metadata, _ := f.preview(t, `"mode":"policy","policy_code":"NoToken"`, strings.Replace(strings.Replace(fields, `"version":1`, `"version":2`, 1), "改名", "再次改名", 1))
	f.call("PUT", policies+"/NoToken", metadata, 200)
	f.call("PUT", keysPath+"/"+id, stale, 409)
	testdb.Exec(t, f.db, "UPDATE tenant_access_key SET expires_at='2020-01-01' WHERE id=?", id)
	renew, impact := f.preview(t, `"mode":"replace","key_id":"`+id+`"`, `"version":1,"name":"续期","expires_at":null,"bindings":[`+grantA+"]")
	if !strings.Contains(impact, `"added":["wechat:GetAccessToken"]`) || !strings.Contains(impact, `"confirmation_required":true`) {
		t.Fatal(impact)
	}
	f.call("PUT", keysPath+"/"+id, renew, 200)
	kid, _ := strconv.ParseInt(id, 10, 64)
	if err := f.repo.CheckKeyAction(t.Context(), 940982, kid, "wxA", tenant.KeyGetAccessToken); err != nil {
		t.Fatal(err)
	}
	f.call("POST", keysPath+"/"+id+"/revoke", "{}", 200)
	f.call("POST", previewPath, `{"mode":"replace","key_id":"`+id+`","version":3,"name":"x","bindings":[`+grantA+"]}", 409)
}

func TestKeyBindingConflict(t *testing.T) {
	f := newPolicyFixture(t)
	for _, code := range []string{"NoToken", "Never"} {
		f.call("POST", policies, `{"code":"`+code+`",`+denyFields+"}", 201)
	}
	id := f.create(t, grantA+","+denyA+","+strings.Replace(denyA, "NoToken", "Never", 1))
	path := keysPath + "/" + id
	f.call("POST", previewPath, `{"mode":"append","key_id":"`+id+`","version":1,"bindings":[{"policy_code":"MessageTarget","appids":["wxB"]},`+grantA+"]}", 409)
	f.call("POST", path+"/bindings", `{"version":1,"name":"test","bindings":[`+grantA+"]}", 400)
	f.call("PUT", path, `{"version":1,"name":"test","appids":["wxA"]}`, 400)
	f.call("POST", previewPath, `{"mode":"replace","key_id":"`+id+`","version":1,"name":"test","bindings":[{"policy_code":"MessageTarget","appids":["wxB"],"appids":["wxA"]}]}`, 400)
	unchanged := f.call("GET", keysPath, "", 200)
	if strings.Contains(unchanged, `"wxB"`) {
		t.Fatal("partial submission")
	}

	selector := `"mode":"replace","key_id":"` + id + `"`
	testdb.Exec(t, f.db, "UPDATE authorizer SET auth_status=0,unauthorized_at=NOW(6) WHERE appid='wxA'")
	one, data := f.preview(t, selector, `"name":"x","version":1,"bindings":[`+grantA+","+denyA+"]")
	if !strings.Contains(data, `"confirmation_required":false`) || !strings.Contains(data, `"restored":[]`) || !strings.Contains(data, `"denied_by":{"wechat:GetAccessToken":["NoToken"]}`) {
		t.Fatal(data)
	}
	f.call("PUT", path, one, 200)
	f.call("PUT", path, one, 409)
	last, data := f.preview(t, selector, `"name":"x","version":2,"bindings":[`+grantA+"]")
	for _, want := range []string{`"confirmation_required":true`, `"allowed":[]`, `"restored":["wechat:GetAccessToken"]`, `"unavailable":["wechat:GetAccessToken"]`} {
		if !strings.Contains(data, want) {
			t.Fatal(data)
		}
	}
	f.call("PUT", path, last, 200)
	testdb.Exec(t, f.db, "UPDATE authorizer SET auth_status=1,tenant_bound_at=NOW(6) WHERE appid='wxA'")
	if !strings.Contains(f.call("GET", keysPath, "", 200), `"allowed":["wechat:GetAccessToken"]`) {
		t.Fatal("same workspace reauthorization did not restore token access")
	}
	appendBody, _ := f.preview(t, `"mode":"append","key_id":"`+id+`"`, `"version":3,"bindings":[`+denyA+"]")
	f.call("POST", path+"/bindings", appendBody, 200)
	kid, _ := strconv.ParseInt(id, 10, 64)
	if !errors.Is(f.repo.CheckKeyAction(t.Context(), 940982, kid, "wxA", tenant.KeyGetAccessToken), tenant.ErrForbidden) {
		t.Fatal("denial not applied")
	}
	stale, _ := f.preview(t, selector, `"name":"x","version":4,"bindings":[`+grantA+"]")
	owners := authorizer.NewRepository(f.db, nil)
	tid := int64(940982)
	if _, err := owners.MoveOwnership(t.Context(), "wxA", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := owners.MoveOwnership(t.Context(), "wxA", &tid); err != nil {
		t.Fatal(err)
	}
	f.call("PUT", path, stale, 409)
	f.call("POST", previewPath, `{`+selector+`,"name":"x","version":4,"bindings":[`+grantA+"]}", 409)
}

func TestKeyBindingConflictScope(t *testing.T) {
	f := newPolicyFixture(t)
	ctx := t.Context()
	f.call("POST", policies, `{"code":"NoToken",`+denyFields+"}", 201)
	id := f.create(t, strings.ReplaceAll(grantA+","+denyA, `"wxA"`, `"wxA","wxB"`))
	keyID, _ := strconv.ParseInt(id, 10, 64)
	exec := func(q string, args ...any) { t.Helper(); testdb.Exec(t, f.db, q, args...) }
	t.Cleanup(func() {
		exec("DELETE FROM mcp_project_grant WHERE token_id=940982")
		exec("DELETE FROM mcp_function_grant WHERE token_id=940982 AND token_kind='personal'")
		exec("DELETE FROM project_mcp_token WHERE id=940982")
	})
	exec("INSERT INTO project_mcp_token(id,member_id,name,digest,fingerprint,created_at) VALUES(940982,-982,'key-test','test-digest','test',NOW())")
	exec("INSERT INTO mcp_project_grant VALUES(-940982,940982,'authorizer','wxA')")
	actor := tenant.KeyActor{TenantID: 940982, UserID: f.uid, TokenID: 940982, TokenVersion: 1}
	if _, err := f.repo.KeyCatalog(ctx, actor); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("old token got read permission", err)
	}
	exec(`INSERT INTO mcp_function_grant VALUES(-940982,'personal',940982,'key.read'),(-940983,'personal',940982,'key.bind'),(-940984,'personal',940982,'key.policy')`)
	catalog, err := f.repo.KeyCatalog(ctx, actor)
	if err != nil || len(catalog.Keys) != 1 || catalog.Keys[0].AccessKey != "" {
		t.Fatal("bad catalog", err)
	}
	noLeak := func(v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil || strings.Contains(string(raw), "wxB") {
			t.Fatal("unscoped result")
		}
	}
	noLeak(catalog)
	change := tenant.KeyBindingChange{Actor: actor, Mode: "policy", Code: "NoToken", Name: "rename", Version: 1, Document: json.RawMessage(denyDoc), Preview: true}
	if _, err := f.repo.ChangeKeyBindings(ctx, change); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("edited shared policy", err)
	}
	change = tenant.KeyBindingChange{Actor: actor, Mode: "delta", KeyID: keyID, Version: 1, Remove: []tenant.KeyBinding{{PolicyCode: "NoToken", AppIDs: []string{"wxA", "wxB"}}}, Preview: true}
	if _, err := f.repo.ChangeKeyBindings(ctx, change); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("mixed scopes accepted", err)
	}
	change.Remove[0].AppIDs = []string{"wxA"}
	preview, err := f.repo.ChangeKeyBindings(ctx, change)
	if err != nil || !preview.ConfirmationRequired || len(preview.Keys[0].Accounts) != 1 {
		t.Fatal("missing restoration", err)
	}
	noLeak(preview)
	change.Preview = false
	change.PreviewVersion = preview.PreviewVersion
	exec("UPDATE authorizer SET tenant_bound_at=DATE_ADD(tenant_bound_at,INTERVAL 1 SECOND) WHERE appid='wxA'")
	if _, err := f.repo.ChangeKeyBindings(ctx, change); !errors.Is(err, tenant.ErrKeyPolicyConflict) {
		t.Fatal("ownership revision ignored", err)
	}
	change.Preview = true
	preview, err = f.repo.ChangeKeyBindings(ctx, change)
	if err != nil {
		t.Fatal(err)
	}
	change.Preview = false
	change.PreviewVersion = preview.PreviewVersion
	exec("UPDATE project_mcp_token SET version=2 WHERE id=940982")
	if _, err := f.repo.ChangeKeyBindings(ctx, change); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("token revision ignored", err)
	}
	change.Actor.TokenVersion = 2
	change.Preview = true
	preview, err = f.repo.ChangeKeyBindings(ctx, change)
	if err != nil {
		t.Fatal(err)
	}
	change.Preview = false
	change.PreviewVersion = preview.PreviewVersion
	applied, err := f.repo.ChangeKeyBindings(ctx, change)
	if err != nil {
		t.Fatal(err)
	}
	noLeak(applied)
	if err = f.repo.CheckKeyAction(ctx, 940982, keyID, "wxA", tenant.KeyGetAccessToken); err != nil {
		t.Fatal(err)
	}
	if err = f.repo.CheckKeyAction(ctx, 940982, keyID, "wxB", tenant.KeyGetAccessToken); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("B also restored")
	}
}

func TestKeyBindingConflictCollation(t *testing.T) {
	f := newPolicyFixture(t)
	// 全角 T 在 MySQL 的 utf8mb4_0900_as_ci 下与 ASCII T 排序相等，但策略代码精确匹配。
	testdb.Exec(t, f.db, "UPDATE authorizer SET appid='wxC',tenant_id=940982 WHERE id=-984")
	f.call("POST", policies, `{"code":"ＴokenAccess",`+denyFields+"}", 201)
	const denyB = `{"policy_code":"ＴokenAccess","appids":["wxB"]}`
	id := f.create(t, `{"policy_code":"TokenAccess","appids":["wxA","wxC"]},`+denyB)
	keyID, _ := strconv.ParseInt(id, 10, 64)
	body, impact := f.preview(t, `"mode":"replace","key_id":"`+id+`"`, `"name":"x","version":1,"bindings":[{"policy_code":"TokenAccess","appids":["wxC"]},`+denyB+"]")
	if !strings.Contains(impact, `"removed":["wechat:GetAccessToken"]`) {
		t.Fatal("preview did not remove A")
	}
	f.call("PUT", keysPath+"/"+id, body, 200)
	if err := f.repo.CheckKeyAction(t.Context(), 940982, keyID, "wxA", tenant.KeyGetAccessToken); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("A still has token access", err)
	}
	if err := f.repo.CheckKeyAction(t.Context(), 940982, keyID, "wxC", tenant.KeyGetAccessToken); err != nil {
		t.Fatal("C lost token access", err)
	}
	if !strings.Contains(f.call("GET", policies+"/ＴokenAccess", "", 200), `"appids":["wxB"]`) {
		t.Fatal("lost B binding")
	}
}

func TestMCPKeyPolicyConfirmation(t *testing.T) {
	f := newPolicyFixture(t)
	f.call("POST", policies, `{"code":"NoToken",`+denyFields+"}", 201)
	f.create(t, strings.Replace(grantA, `"wxA"`, `"wxA","wxB"`, 1)+","+denyA)
	actor := project.Actor{TenantID: 940982, UserID: f.uid}
	token := project.Token{Name: "test", Grants: []string{"key.read", "key.policy"}, AppIDs: []string{"wxA"}}
	secret, err := f.projects.SaveToken(t.Context(), actor, &token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, f.db, "DELETE FROM operation_log WHERE tenant_id=940982")
		testdb.Exec(t, f.db, "DELETE FROM mcp_project_grant WHERE token_id=?", token.ID)
		testdb.Exec(t, f.db, "DELETE FROM mcp_function_grant WHERE token_kind='personal' AND token_id=?", token.ID)
		testdb.Exec(t, f.db, "DELETE FROM project_mcp_token WHERE id=?", token.ID)
	})
	request := func(version int) string {
		t.Helper()
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"update_key_policy","arguments":{"code":"NoToken","version":%d,"name":"change","document":{"Version":"1","Statement":[{"Effect":"Allow","Action":["wechat:GetAccessToken"]}]}}}}`, version)
		req := httptest.NewRequest("POST", "https://workspace.example/api/v1/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		f.mcp.ServeHTTP(w, req)
		var out struct {
			Result struct{ Content []struct{ Text string } }
		}
		var link struct {
			ID string `json:"request_id"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Result.Content) != 1 || json.Unmarshal([]byte(out.Result.Content[0].Text), &link) != nil || len(link.ID) != 26 {
			t.Fatal(w.Body)
		}
		return "/mcp-confirmations/" + link.ID
	}
	const approve = `{"decision":"approve"}`
	path := request(1)
	if preview := f.call("GET", path, "", 200); !strings.Contains(preview, `"restored":["wechat:GetAccessToken"]`) || strings.Contains(preview, "wxB") {
		t.Fatal(preview)
	}
	f.call("POST", path, `{"decision":"approve","version":3}`, 400)
	if result := f.call("POST", path, approve, 200); !strings.Contains(result, `"version":2`) || strings.Contains(result, "wxA") {
		t.Fatal(result)
	}
	log := f.logs.rows[len(f.logs.rows)-1]
	detail := fmt.Sprint(log.Detail["change"])
	if log.Action != "mcp.confirm" || !strings.Contains(detail, "wxA") || !strings.Contains(detail, "wechat:GetAccessToken") || strings.Contains(detail, "wxB") || strings.Contains(detail, "document") {
		t.Fatal(log)
	}
	f.call("POST", path, approve, 403)
	path = request(2)
	if err := f.projects.Revoke(t.Context(), actor, token.ID); err != nil {
		t.Fatal(err)
	}
	f.call("GET", path, "", 403)
	f.call("POST", path, approve, 403)
	if f.logs.rows[len(f.logs.rows)-1].Detail["change"] != nil {
		t.Fatal("failed request logged as a change")
	}
}

func TestKeyActionAvailability(t *testing.T) {
	f := newPolicyFixture(t)
	testdb.Exec(t, f.db, `UPDATE authorizer SET account_type=1,service_type=2,raw_info='{"verify_type_info":{"id":0}}' WHERE appid='wxB'`)
	const bindings = `{"policy_code":"MessageSend","appids":["wxA","wxB"]},{"policy_code":"UserIdentity","appids":["wxA","wxB"]}`
	f.create(t, bindings)
	const login, identity, mp, oa, template = tenant.KeyCode2Session, tenant.KeyGetUnionID, tenant.KeySendSubscribeMessage, tenant.KeySendSubscribeNotification, tenant.KeySendTemplateMessage
	check := func(index int, allowed, unavailable []tenant.KeyAction) {
		t.Helper()
		catalog, err := f.repo.KeyCatalog(t.Context(), tenant.KeyActor{TenantID: 940982, UserID: f.uid})
		if err != nil {
			t.Fatal(err)
		}
		a := catalog.Keys[0].Accounts[index]
		if !slices.Equal(a.Allowed, allowed) || !slices.Equal(a.Unavailable, unavailable) {
			t.Errorf("%s allowed=%v unavailable=%v", a.AppID, a.Allowed, a.Unavailable)
		}
	}
	check(0, []tenant.KeyAction{login}, []tenant.KeyAction{identity, mp})
	check(1, nil, []tenant.KeyAction{identity, oa, template})
	testdb.Exec(t, f.db, "UPDATE authorizer SET func_ids='[18,25]' WHERE appid='wxA'")
	check(0, []tenant.KeyAction{login, identity, mp}, nil)
	testdb.Exec(t, f.db, "UPDATE authorizer SET tenant_bound_at=NULL WHERE appid='wxA'")
	check(0, nil, []tenant.KeyAction{login, identity, mp})
	for _, id := range []int{7, 100, 101} {
		testdb.Exec(t, f.db, "UPDATE authorizer SET func_ids=JSON_ARRAY(24,89,?) WHERE appid='wxB'", id)
		check(1, []tenant.KeyAction{identity, oa, template}, nil)
	}
	testdb.Exec(t, f.db, "UPDATE authorizer SET account_type=0 WHERE appid='wxB'")
	check(1, nil, nil)
}

func TestKeyTokenGrants(t *testing.T) {
	f := newPolicyFixture(t)
	const path = "/mcp-tokens"
	const grants = `"grants":["key.read","key.bind","key.policy"],"all_appids":true`
	const create = `{"name":"test",` + grants + "}"
	exec := func(q string) { t.Helper(); testdb.Exec(t, f.db, q) }
	t.Cleanup(func() {
		exec("DELETE FROM mcp_project_grant WHERE token_id IN (SELECT id FROM project_mcp_token WHERE member_id=-982)")
		exec("DELETE FROM mcp_function_grant WHERE token_kind='personal' AND token_id IN (SELECT id FROM project_mcp_token WHERE member_id=-982)")
		exec("DELETE FROM project_mcp_token WHERE member_id=-982")
		exec("DELETE FROM tenant_role_permission WHERE tenant_id=940982")
	})
	check := func(enabled bool) {
		t.Helper()
		var data struct{ Actions map[string][]string }
		if json.Unmarshal([]byte(f.call("GET", path, "", 200)), &data) != nil || len(data.Actions["account.read"]) == 0 {
			t.Fatal("missing account tools")
		}
		for _, key := range []string{"key.read", "key.bind", "key.policy"} {
			if (len(data.Actions[key]) > 0) != enabled {
				t.Errorf("%s available, want %t", key, enabled)
			}
		}
	}
	exec("UPDATE access_key_policy_state SET enabled=0 WHERE id=-1")
	check(false)
	f.call("POST", path, create, 403)
	exec("UPDATE access_key_policy_state SET enabled=1 WHERE id=-1")
	check(true)
	var token struct{ ID string }
	if json.Unmarshal([]byte(f.call("POST", path, create, 200)), &token) != nil || token.ID == "" {
		t.Fatal("token creation failed")
	}
	exec("UPDATE tenant_member SET role=2 WHERE id=-982")
	check(false)
	f.call("POST", path, create, 403)
	f.call("PUT", path+"/"+token.ID, `{"name":"renamed","version":1,`+grants+"}", 403)
	f.call("PUT", path+"/"+token.ID, `{"name":"renamed","version":1,"grants":["account.read"],"all_appids":true}`, 200)
	exec("INSERT INTO tenant_role_permission(id,tenant_id,role,permission_key,created_at,updated_at) VALUES(-982,940982,2,'access_key.manage',NOW(),NOW())")
	check(true)
	exec("UPDATE tenant_member SET role=3 WHERE id=-982")
	check(false)
	f.call("POST", path, create, 403)
}
