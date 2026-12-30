//go:build integration

package userapi

import (
	"context"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type keyTokens struct {
	calls  int
	during func()
	audit  []tokenaudit.Record
}

func (p *keyTokens) Token(_ context.Context, app string) (string, error) {
	p.calls++
	if p.during != nil {
		p.during()
	}
	return "issued-" + app, nil
}
func (p *keyTokens) Record(r tokenaudit.Record) { p.audit = append(p.audit, r) }

func enableTestPolicies(t *testing.T, db *sql.DB, tid, keyID int64) func(int64, string) {
	t.Helper()
	ids := testdb.IDGen(t, db, "access_key_policy_binding")
	t.Cleanup(func() {
		testdb.Exec(t, db, "UPDATE access_key_policy_state SET enabled=0 WHERE id=-1")
		testdb.Exec(t, db, "DELETE FROM access_key_policy_binding WHERE key_id=?", keyID)
		testdb.Exec(t, db, "DELETE FROM access_key_policy WHERE tenant_id=?", tid)
	})
	testdb.Exec(t, db, "UPDATE access_key_policy_state SET enabled=1 WHERE id=-1")
	testdb.Exec(t, db, `INSERT INTO access_key_policy(id,tenant_id,code,name,document,kind)
		VALUES(-940970,?,'Excluded','Excluded','{"Version":"1","Statement":[{"Effect":"Deny","Action":["wechat:GetAccessToken","oa:SendTemplateMessage","mp:MessageTarget"]}]}','custom')`, tid)
	return func(policyID int64, app string) {
		t.Helper()
		id, err := ids.Next(t.Context(), "access_key_policy_binding")
		if err != nil {
			t.Fatal(err)
		}
		testdb.Exec(t, db, "INSERT INTO access_key_policy_binding(id,key_id,policy_id,authorizer_appid) VALUES(?,?,?,?)", id, keyID, policyID, app)
	}
}

func TestWorkspaceAccessKeys(t *testing.T) {
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "tenant_access_key", "access_key_authorizer")
	repo := tenant.NewRepository(db, ids)
	exec := func(q string, args ...any) { t.Helper(); testdb.Exec(t, db, q, args...) }
	exec("INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(940962,'keys',1,NOW(),NOW())")
	t.Cleanup(func() {
		exec("DELETE FROM access_key_authorizer WHERE key_id IN (SELECT id FROM tenant_access_key WHERE tenant_id=940962)")
		for _, table := range []string{"tenant_access_key", "tenant_member", "tenant_role_permission"} {
			exec("DELETE FROM " + table + " WHERE tenant_id=940962")
		}
		exec("DELETE FROM authorizer WHERE id IN (-962,-963,-964)")
		exec("DELETE FROM tenant WHERE id=940962")
	})
	exec("INSERT INTO authorizer(id,appid,tenant_id,auth_status,created_at,updated_at) VALUES (-962,'wxkey1',940962,1,NOW(),NOW()),(-963,'wxkey2',940962,1,NOW(),NOW()),(-964,'wxother',940963,1,NOW(),NOW())")
	f := newFixture(t)
	sid := f.loginSMS(t)
	exec("INSERT INTO account(id,phone,created_at,updated_at) VALUES(?,'19900400962',NOW(),NOW())", f.accounts.row.ID)
	t.Cleanup(func() { exec("DELETE FROM account WHERE id=?", f.accounts.row.ID) })
	exec("INSERT INTO tenant_member VALUES(-962,940962,?,2,NOW(),NOW())", f.accounts.row.ID)
	f.router = gin.New()
	tokens := &keyTokens{}
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	New(Deps{KeyBox: box, Cache: f.cache, Accounts: f.accounts, Sessions: usersession.NewStore(f.cache), Management: repo, AccessKeys: repo, KeyTokens: tokens, TokenAudit: tokens, Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	const base = "/tenants/940962/access-keys"
	type pair struct {
		ID              string
		AK              string `json:"access_key"`
		Secret          string `json:"-"`
		ServerPublicKey []byte `json:"server_public_key"`
	}
	call := func(req *http.Request, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil || res.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s want %d got %d", req.Method, req.URL.Path, want, res.Code)
		}
		return string(res.Data)
	}
	manage := func(method, suffix, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+base+suffix, strings.NewReader(body))
		req.AddCookie(sid)
		req.Header.Set("X-Workspace-Request", "1")
		return call(req, want)
	}
	exchange := func(k pair, app string, want int) {
		t.Helper()
		before := tokens.calls
		body := `{"appid":"` + app + `"}`
		req := httptest.NewRequest(http.MethodPost, exchangePath, strings.NewReader(body))
		if err := accesskey.NewSigner(k.AK, k.Secret).Sign(req, []byte(body)); err != nil {
			t.Fatal(err)
		}
		data := call(req, want)
		if want == 200 && !strings.Contains(data, `"access_token":"issued-`+app+`"`) {
			t.Fatal("missing token")
		}
		if want != 200 && (strings.Contains(data, "issued-") || tokens.during == nil && before != tokens.calls) {
			t.Fatal("unauthorized token access")
		}
	}
	manage("GET", "", "", 403)
	exec("INSERT INTO tenant_role_permission(id,tenant_id,role,permission_key,created_at,updated_at) VALUES(-962,940962,2,'access_key.manage',NOW(),NOW())")
	client, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manage("POST", "", `{"name":"订单","appids":["wxkey1"]}`, 400)
	create := `{"client_public_key":"` + base64.StdEncoding.EncodeToString(client.PublicKey().Bytes()) + `","name":"订单","appids":["wxkey1","wxkey2"],"expires_at":null}`
	for _, body := range []string{strings.Replace(create, "wxkey2", "wxother", 1), strings.Replace(create, "null", `"2020-01-01T00:00:00Z"`, 1), `{"name":"empty","appids":[]}`} {
		manage("POST", "", body, 400)
	}
	if res, _ := f.request(t, "POST", base, create, sid); res.Code != 400 {
		t.Fatal("missing workspace header accepted")
	}
	issue := func() pair {
		var k pair
		data := manage("POST", "", create, 201)
		if strings.Contains(data, "secret") || json.Unmarshal([]byte(data), &k) != nil || k.ID == "" || k.AK == "" {
			t.Fatal("invalid key response")
		}
		peer, err := ecdh.P256().NewPublicKey(k.ServerPublicKey)
		if err != nil {
			t.Fatal(err)
		}
		shared, err := client.ECDH(peer)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := hkdf.Key(sha256.New, shared, []byte(k.AK), "wxcp-access-secret-v1", 32)
		if err != nil {
			t.Fatal(err)
		}
		k.Secret = base64.RawURLEncoding.EncodeToString(raw)
		var enc string
		if err := db.QueryRow("SELECT secret_enc FROM tenant_access_key WHERE id=?", k.ID).Scan(&enc); err != nil || strings.Contains(enc, k.Secret) {
			t.Fatal("secret storage")
		}
		return k
	}
	k, k2 := issue(), issue()
	if k.AK == k2.AK || k.Secret == k2.Secret {
		t.Fatal("reused credentials")
	}
	list := manage("GET", "", "", 200)
	if !strings.Contains(list, k.AK) || strings.Contains(list, "secret") || strings.Contains(list, k.Secret) {
		t.Fatal("unsafe list")
	}
	exchange(k, "wxkey1", 200)
	exchange(k, "wxkey2", 200)
	exchange(k, "wxother", 403)
	exchange(k, "WXKEY1", 403)
	const body = `{"appid":"wxkey1"}`
	const nonce = "0123456789abcdef0123456789abcdef"
	timestamp := strconv.FormatInt(time.Now().Unix()+60, 10)
	request := func() *http.Request { return signedTokenRequest(k.AK, k.Secret, body, timestamp, nonce) }
	before := tokens.calls
	tampered := request()
	tampered.Body = io.NopCloser(strings.NewReader(`{"appid":"wxkey2"}`))
	call(tampered, 401)
	changedSpace := request()
	changedSpace.Body = io.NopCloser(strings.NewReader(`{ "appid": "wxkey1" }`))
	call(changedSpace, 401)
	changedTime := request()
	changedTime.Header.Set("X-Timestamp", strconv.FormatInt(time.Now().Unix()-1, 10))
	call(changedTime, 401)
	changedNonce := request()
	changedNonce.Header.Set("X-Nonce", strings.Repeat("f", 32))
	call(changedNonce, 401)
	call(request(), 200)
	call(request(), 401)
	call(signedTokenRequest(k.AK, k.Secret, `{"appid":"wxkey2"}`, timestamp, nonce), 401)
	if tokens.calls != before+1 {
		t.Fatal("tampered or replayed signature reached provider")
	}
	keyID, ok := positiveID(k.ID)
	if !ok {
		t.Fatal("invalid key id")
	}
	if err := repo.RevokeAccessKey(t.Context(), 940963, keyID); err == nil {
		t.Fatal("foreign workspace revoked key")
	}
	bad := k
	bad.Secret = k2.Secret
	exchange(bad, "wxkey1", 401)
	const edit = `{"name":"订单","appids":["wxkey1"],"expires_at":"2099-01-01T00:00:00Z","version":1,"allow_subscribe_send":true,"allow_oa_template_send":true}`
	manage("PUT", "/"+k.ID, edit, 200)
	detail := f.logs.rows[len(f.logs.rows)-1].Detail
	if detail["allow_subscribe_send"] != true || detail["allow_oa_subscribe_send"] != false || detail["allow_oa_template_send"] != true {
		t.Fatal("missing message opt-ins in audit")
	}
	manage("PUT", "/"+k.ID, edit, 409)
	exchange(k, "wxkey2", 403)
	exchange(k2, "wxkey2", 200)
	exec("UPDATE tenant SET status=0 WHERE id=940962")
	exchange(k, "wxkey1", 403)
	exec("UPDATE tenant SET status=1 WHERE id=940962")
	exec("UPDATE authorizer SET auth_status=2 WHERE id=-962")
	exchange(k, "wxkey1", 403)
	exec("UPDATE authorizer SET auth_status=1,tenant_bound_at='2025-01-01',unauthorized_at='2025-01-02' WHERE id=-962")
	exchange(k, "wxkey1", 403)
	manage("POST", "", create, 400)
	exec("UPDATE authorizer SET tenant_bound_at='2025-01-03' WHERE id=-962")
	exchange(k, "wxkey1", 200)
	exec("UPDATE tenant_access_key SET expires_at='2020-01-01' WHERE id=?", k.ID)
	exchange(k, "wxkey1", 403)
	repoAuth := authorizer.NewRepository(db, ids)
	if _, err := repoAuth.UnbindOwnership(t.Context(), "wxkey2", 940962); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE authorizer SET tenant_id=940962 WHERE id=-963")
	exchange(k2, "wxkey2", 403)
	tokens.during = func() { manage("POST", "/"+k2.ID+"/revoke", "", 200) }
	exchange(k2, "wxkey1", 403)
	tokens.during = nil
	exchange(k2, "wxkey1", 403)
	manage("PUT", "/"+k2.ID, edit, 409)
	exec("UPDATE tenant_access_key SET expires_at=? WHERE id=?", time.Now().Add(-time.Minute), k.ID)
	exchange(k, "wxkey1", 403)
	exec("UPDATE tenant_access_key SET expires_at=? WHERE id=?", time.Now().Add(time.Minute), k.ID)
	exchange(k, "wxkey1", 200)
	bind := enableTestPolicies(t, db, 940962, keyID)
	exchange(k, "wxkey1", 403) // 无策略时不能回读旧账号范围
	bind(-3, "wxkey1")
	exchange(k, "wxkey1", 200)
	exchange(k, "WXKEY1", 403)
	tokens.during = func() { bind(-940970, "wxkey1") }
	before = tokens.calls
	exchange(k, "wxkey1", 403)
	if tokens.calls != before+1 {
		t.Fatal("missing in-flight policy change")
	}
	tokens.during = nil
	exchange(k, "wxkey1", 403)
	logs, _ := json.Marshal([]any{tokens.audit, f.logs.rows})
	if len(tokens.audit) == 0 || strings.Contains(string(logs), k.Secret) || strings.Contains(string(logs), "issued-") {
		t.Fatal("unsafe audit")
	}
}

func TestMessageKeyScopeAndTargets(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	repo := tenant.NewRepository(db, testdb.IDGen(t, db, "tenant_access_key", "access_key_authorizer"))
	exec := func(q string, args ...any) { t.Helper(); testdb.Exec(t, db, q, args...) }
	const tid = 940971
	const uid = 940972
	exec("INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(940971,'messages',1,NOW(),NOW())")
	t.Cleanup(func() {
		exec("DELETE FROM access_key_authorizer WHERE key_id IN (SELECT id FROM tenant_access_key WHERE tenant_id=940971)")
		for _, table := range []string{"tenant_access_key", "member_authorizer", "tenant_member"} {
			exec("DELETE FROM " + table + " WHERE tenant_id=940971")
		}
		exec("DELETE FROM authorizer WHERE id IN (-971,-972,-973)")
		exec("DELETE FROM account WHERE id=940972")
		exec("DELETE FROM admin_user WHERE id=940973")
		exec("DELETE FROM tenant WHERE id=940971")
	})
	exec("INSERT INTO account(id,phone,created_at,updated_at) VALUES(940972,'19900400972',NOW(),NOW())")
	exec("INSERT INTO admin_user(id,username,password_hash,created_at,updated_at) VALUES(940973,'msgtest','',NOW(),NOW())")
	exec("INSERT INTO tenant_member VALUES(-971,940971,940972,3,NOW(),NOW())")
	exec("INSERT INTO member_authorizer VALUES(-971,940971,940972,'wxTarget',NOW(),NOW())")
	exec(`INSERT INTO authorizer(id,appid,tenant_id,account_type,tenant_bound_at,created_at,updated_at)
 VALUES(-971,'wxTarget',940971,2,NOW(),NOW(),NOW()),(-972,'wxOtherMP',940971,2,NOW(),NOW(),NOW()),(-973,'wxOA',940971,1,NOW(),NOW(),NOW())`)
	exec("UPDATE authorizer SET func_ids='[18,25]' WHERE id IN (-971,-972)")
	exec(`UPDATE authorizer SET service_type=2,func_ids='[7,24,89]',raw_info='{"verify_type_info":{"id":0}}' WHERE id=-973`)
	k := tenant.AccessKey{Key: "ak_msg", AccessKeyConfig: tenant.AccessKeyConfig{Name: "msg", AppIDs: []string{"wxTarget", "wxOA"}}}
	for v, enabled := range []string{"", "mp_subscribe", "oa_template", "oa_subscribe"} {
		k.Version = v
		k.AllowSubscribeSend = enabled == "mp_subscribe"
		k.AllowOASubscribeSend = enabled == "oa_subscribe"
		k.AllowOATemplateSend = enabled == "oa_template"
		if err := repo.SaveAccessKey(ctx, tid, &k, "sealed"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := repo.CheckAccessKey(ctx, k.Key, "wxTarget"); err != nil {
			t.Fatal(err)
		}
		for kind, app := range map[string]string{"mp_subscribe": "wxTarget", "oa_template": "wxOA", "oa_subscribe": "wxOA"} {
			_, _, _, err := repo.CheckMessageKey(ctx, k.Key, app, kind)
			idErr := repo.CheckMessageKeyID(ctx, tid, k.ID, app, kind)
			if (err == nil) != (kind == enabled) || (idErr == nil) != (kind == enabled) {
				t.Fatalf("enabled=%s kind=%s err=%v idErr=%v", enabled, kind, err, idErr)
			}
		}
	}
	member, err := repo.ListMessageTargets(ctx, tid, uid)
	if err != nil || len(member) != 1 || member[0].AppID != "wxTarget" {
		t.Fatal(member, err)
	}
	platform, err := repo.ListPlatformMessageTargets(ctx, tid, 940973)
	if err != nil || len(platform) != 2 {
		t.Fatal(platform, err)
	}
	target, err := repo.KeyMessageTarget(ctx, tid, k.ID, "wxTarget")
	if err != nil || target != member[0] {
		t.Fatal(target, err)
	}
	denied := func(err error) {
		t.Helper()
		if !errors.Is(err, tenant.ErrForbidden) {
			t.Fatalf("expected denied, got %v", err)
		}
	}
	_, err = repo.KeyMessageTarget(ctx, tid, k.ID, "wxOtherMP")
	denied(err)
	denied(repo.CheckMessageKeyID(ctx, tid+1, k.ID, "wxOA", "oa_subscribe"))
	exec("UPDATE authorizer SET tenant_id=940970 WHERE id=-971")
	denied(repo.CheckMessageTarget(ctx, tid, uid, target.AppID, target.Ownership))
	exec("UPDATE authorizer SET tenant_id=940971,tenant_bound_at=tenant_bound_at+INTERVAL 1 MICROSECOND WHERE id=-971")
	denied(repo.CheckMessageTarget(ctx, tid, uid, target.AppID, target.Ownership))
	denied(repo.CheckPlatformMessageTarget(ctx, tid, 940973, target.AppID, target.Ownership))
	denied(repo.CheckKeyMessageTarget(ctx, tid, k.ID, target.AppID, target.Ownership))
	exec("UPDATE authorizer SET auth_status=0 WHERE id=-971")
	_, err = repo.KeyMessageTarget(ctx, tid, k.ID, "wxTarget")
	denied(err)
	exec("UPDATE authorizer SET auth_status=1 WHERE id=-971")
	if err := repo.CheckKeyAction(ctx, tid, k.ID, "wxTarget", tenant.KeyMessageTarget); err != nil {
		t.Fatal(err)
	}
	bind := enableTestPolicies(t, db, tid, k.ID)
	denied(repo.CheckMessageKeyID(ctx, tid, k.ID, "wxOA", "oa_subscribe"))
	if _, err = repo.KeyMessageTarget(ctx, tid, k.ID, "wxTarget"); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("stale key scope", err)
	}
	bind(-2, "wxOA")
	bind(-940970, "wxOA")
	denied(repo.CheckMessageKeyID(ctx, tid, k.ID, "wxOA", "oa_template"))
	denied(repo.CheckMessageKeyID(ctx, tid, k.ID, "wxOA", "mp_subscribe"))
	denied(repo.CheckMessageKeyID(ctx, tid+1, k.ID, "wxOA", "oa_subscribe"))
	if err := repo.CheckMessageKeyID(ctx, tid, k.ID, "wxOA", "oa_subscribe"); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE authorizer SET raw_info=NULL WHERE id=-973")
	denied(repo.CheckMessageKeyID(ctx, tid, k.ID, "wxOA", "oa_subscribe"))
	exec(`UPDATE authorizer SET raw_info='{"verify_type_info":{"id":0}}' WHERE id=-973`)
	bind(-4, "wxOtherMP")
	if err := repo.CheckKeyAction(ctx, tid, k.ID, "wxOtherMP", tenant.KeyMessageTarget); err != nil {
		t.Fatal(err)
	}
	denied(repo.CheckKeyAction(ctx, tid, k.ID, "wxothermp", tenant.KeyMessageTarget))
	denied(repo.CheckKeyAction(ctx, tid, k.ID, "wxOA", tenant.KeyMessageTarget))
	if _, err := repo.KeyMessageTarget(ctx, tid, k.ID, "wxOtherMP"); err != nil {
		t.Fatal(err)
	}
	_, _, err = repo.CheckAccessKey(ctx, k.Key, "wxOtherMP")
	denied(err)
	_, _, _, err = repo.CheckCode2SessionKey(ctx, k.Key, "wxOtherMP")
	denied(err)
	_, _, _, err = repo.CheckUnionIDKey(ctx, k.Key, "wxOtherMP")
	denied(err)
	denied(repo.CheckMessageKeyID(ctx, tid, k.ID, "wxOtherMP", "mp_subscribe"))
	bind(-1, "wxOtherMP")
	if _, _, _, err = repo.CheckCode2SessionKey(ctx, k.Key, "wxOtherMP"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = repo.CheckUnionIDKey(ctx, k.Key, "wxOtherMP"); err != nil {
		t.Fatal(err)
	}
	bind(-940970, "wxOtherMP")
	denied(repo.CheckKeyAction(ctx, tid, k.ID, "wxOtherMP", tenant.KeyMessageTarget))
	bind(-2, "wxOtherMP")
	snapshot, err := repo.KeyMessageTarget(ctx, tid, k.ID, "wxOtherMP")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.CheckKeyMessageTarget(ctx, tid, k.ID, "wxOtherMP", snapshot.Ownership); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = repo.CheckMessageKey(ctx, k.Key, "wxOtherMP", "mp_subscribe"); err != nil {
		t.Fatal(err)
	}
	denied(repo.CheckMessageKeyID(ctx, tid, k.ID, "wxOtherMP", "oa_template"))
	exec("UPDATE tenant_access_key SET expires_at=? WHERE id=?", time.Now().Add(-time.Minute), k.ID)
	denied(repo.CheckKeyMessageTarget(ctx, tid, k.ID, "wxOtherMP", snapshot.Ownership))
	denied(repo.CheckMessageKeyID(ctx, tid, k.ID, "wxOA", "oa_subscribe"))
	_, _, _, err = repo.CheckMessageKey(ctx, k.Key, "wxOA", "oa_subscribe")
	denied(err)
	exec("UPDATE tenant_access_key SET expires_at=NULL WHERE id=?", k.ID)
	if err := repo.RevokeAccessKey(ctx, tid, k.ID); err != nil {
		t.Fatal(err)
	}
	_, _, _, err = repo.CheckMessageKey(ctx, k.Key, "wxOA", "oa_subscribe")
	denied(err)
}
