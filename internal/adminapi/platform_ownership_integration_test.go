//go:build integration

package adminapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/userapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type ownershipRegistry struct {
	*fakeRegistry
	events        *callback.Repository
	afterExchange func()
	profiles      *authorizer.Repository
	app           string
}

func (r ownershipRegistry) AuthorizerRepo() adminapi.AuthorizerStore { return r.profiles }
func (r *ownershipRegistry) CallbackRepo() adminapi.CallbackStore    { return r.events }
func (r *ownershipRegistry) PreAuthCodeExpiry(ctx context.Context) (string, int, error) {
	code, err := r.PreAuthCode(ctx)
	return code, 600, err
}
func (r *ownershipRegistry) Exchange(context.Context, string) (string, error) {
	if r.afterExchange != nil {
		r.afterExchange()
	}
	return r.app, nil
}

func TestPlatformOwnershipAndVisibility(t *testing.T) {
	ctx := context.Background()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "admin_user", "account", "tenant", "tenant_member", "tenant_role_permission", "operation_log", "authorizer", "callback_event", "template_tenant", "template_visibility")
	profiles := authorizer.NewRepository(db, ids)
	tenants := tenant.NewRepository(db, ids)
	accounts := account.NewRepository(db, ids)
	policies := mpdev.NewVisibilityRepository(db, ids)
	logs := oplog.NewRepository(db, ids)
	addr := os.Getenv("WXC_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("需要 WXC_TEST_REDIS_ADDR")
	}
	mc := cache.NewRedis(addr, "", 0)
	admins := adminuser.NewRepository(db, ids)
	sessions := adminsession.NewStore(mc, "test:p5-ownership:", time.Minute)
	makeAdmin := func(name string) *http.Cookie {
		t.Helper()
		u, err := admins.Create(ctx, name, "unused")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			testdb.Exec(t, db, "DELETE FROM operation_log WHERE actor_type=1 AND actor_id=?", u.ID)
			testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", u.ID)
		})
		sid, err := sessions.CreateAdmin(ctx, u.ID, u.SessionVersion)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := sessions.DestroyAdmin(ctx, sid); err != nil {
				t.Error(err)
			}
		})
		return &http.Cookie{Name: adminsession.CookieAdmin, Value: sid}
	}
	operator, secondOperator := makeAdmin("p5-ownership-op"), makeAdmin("p5-ownership-second")
	owner, _, err := accounts.GetOrCreateByPhone(ctx, "19958000019")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM operation_log WHERE actor_type=2 AND actor_id=?", owner.ID)
		testdb.Exec(t, db, "DELETE FROM account WHERE id=?", owner.ID)
	})
	makeTenant := func(name string) *tenant.Tenant {
		t.Helper()
		row, err := tenants.Create(ctx, tenant.CreateParams{Name: name, OwnerAccountID: owner.ID})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			for _, table := range []string{"tenant_role_permission", "tenant_member"} {
				testdb.Exec(t, db, "DELETE FROM "+table+" WHERE tenant_id=?", row.ID)
			}
			testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", row.ID)
		})
		return row
	}
	a, b := makeTenant("p5-ownership-A"), makeTenant("p5-ownership-B")
	const app = "p5-ownership-app"
	if err := profiles.SetAuthStatus(ctx, app, 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, table := range []string{"member_authorizer", "authorizer_endpoint"} {
			testdb.Exec(t, db, "DELETE FROM "+table+" WHERE authorizer_appid=?", app)
		}
		testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid=?", app)
	})
	const templateID = 9754321
	t.Cleanup(func() {
		if err := policies.Delete(ctx, templateID); err != nil {
			t.Error(err)
		}
	})
	reg := &ownershipRegistry{
		fakeRegistry: &fakeRegistry{
			initialized: true, appID: testComponentAppID, tokens: &fakeTokens{},
			replayer: &fakeReplayer{},
			mpdev:    &fakeMPDev{templates: []wxopen.Template{{TemplateID: templateID}}},
		},
		events: callback.NewRepository(db, ids), profiles: profiles, app: app,
	}
	r := gin.New()
	admin := adminapi.New(adminapi.Deps{Users: admins, AdminSession: sessions, Profiles: profiles, Tenants: tenants, Registry: reg, MC: mc, Logger: slog.Default(), Oplog: logs, TemplatePolicies: policies})
	admin.Register(r.Group("/api/admin/v1"))
	us := usersession.NewStore(mc)
	sid, err := us.Create(ctx, owner.ID, owner.SessionVersion, owner.PasswordHash)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := us.Destroy(ctx, sid); err != nil {
			t.Error(err)
		}
	})
	customer := &http.Cookie{Name: usersession.CookieName, Value: sid}
	userapi.New(userapi.Deps{Accounts: accounts, Tenants: tenants, Management: tenants, Ownership: profiles, Claims: profiles, AuthFlow: reg, RedirectHosts: []string{"portal.example"}, Sessions: us, Cache: mc, Oplog: logs, TemplatePolicies: policies, Authorizers: admin.TenantAuthorizers()}).Register(r.Group("/api/v1"))
	call := func(cookie *http.Cookie, method, path, body string, want int) json.RawMessage {
		t.Helper()
		w := doWithCookie(r, method, path, body, cookie)
		e := decode(t, w)
		if (want < 1000 && e.Code != want) || (want >= 1000 && e.SubCode != want) {
			t.Fatalf("%s %s => %s, want %d", method, path, w.Body, want)
		}
		return e.Data
	}
	const base = "/api/admin/v1"
	req := func(method, path, body string, want int) json.RawMessage {
		t.Helper()
		return call(operator, method, base+path, body, want)
	}
	t.Run("write audit coverage", func(t *testing.T) {
		// Exercise each registered protected write with an authenticated session. Invalid
		// identifiers/bodies leave real records intact while testing failure auditing.
		countLogs := func() int {
			t.Helper()
			var n int
			if err := db.QueryRow("SELECT COUNT(*) FROM operation_log WHERE actor_type=1 AND actor_name='p5-ownership-op'").Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		for _, route := range r.Routes() {
			if !strings.HasPrefix(route.Path, base+"/") || route.Method == "GET" || strings.HasPrefix(route.Path, base+"/setup/") || route.Path == base+"/auth/login" || route.Path == base+"/auth/logout" {
				continue
			}
			switch route.Path {
			case base + "/accounts/:id/phone", base + "/platform/public-site/upload-token":
				// Phone reveal audits the actual disclosure; issuing an upload policy does not mutate settings.
				continue
			}
			path := strings.NewReplacer(":appid", "bad!appid", ":tid", "bad", ":id", "bad", ":key", "missing").Replace(route.Path)
			before := countLogs()
			w := doWithCookie(r, route.Method, path, "{", operator)
			if after := countLogs(); after != before+1 {
				t.Errorf("%s %s response=%s did not append one audit (%d -> %d)", route.Method, route.Path, w.Body, before, after)
			}
		}
	})
	t.Run("default policy", func(t *testing.T) {
		p := decodeMap(t, req("GET", "/platform/templates", "", 200))["items"].([]any)[0].(map[string]any)
		if p["visibility"] != float64(2) {
			t.Fatal(p)
		}
	})
	stateFromLink := func(data json.RawMessage) string {
		t.Helper()
		link, err := url.Parse(decodeMap(t, data)["url"].(string))
		if err != nil {
			t.Fatal(err)
		}
		redirect, err := url.Parse(link.Query().Get("redirect_uri"))
		if err != nil || redirect.Query().Get("k") != "v" || redirect.Query().Get("state") == "" {
			t.Fatalf("invalid redirect %v %v", redirect, err)
		}
		return redirect.Query().Get("state")
	}
	platformState := func(target string) string {
		return stateFromLink(req("GET", "/platform/auth-url?redirect_uri=https%3A%2F%2Fadmin.example%2Ffinish%3Fk%3Dv"+target, "", 200))
	}
	claimBody := func(state, code string) string { return fmt.Sprintf(`{"state":%q,"auth_code":%q}`, state, code) }
	freshClaim := func(target string) string {
		st := platformState(target)
		return claimBody(st, "test-private-code-"+st)
	}
	const claim = "/platform/authorizers/claim"
	const move = "/authorizers/" + app + "/ownership"
	tidA, tidB := fmt.Sprint(a.ID), fmt.Sprint(b.ID)
	// Browser claims share a single use across tenants and platform.
	{
		tenantBase := "/api/v1/tenants/" + tidA
		tenantState := func() string {
			return stateFromLink(call(customer, "GET", tenantBase+"/auth-url?redirect_uri=https%3A%2F%2Fportal.example%2Ffinish%3Fk%3Dv", "", 200))
		}
		tenantClaim := tenantBase + "/authorizers/claim"
		first := tenantState()
		code := "test-code-" + first
		call(customer, "POST", tenantClaim, claimBody(first, code), 200)
		call(customer, "DELETE", tenantBase+"/authorizers/"+app+"/ownership", "", 200)
		call(customer, "POST", tenantClaim, claimBody(tenantState(), code), 40003)
		req("POST", claim, claimBody(platformState(""), code), 40003)
		if owner, err := profiles.TenantOf(ctx, app); err != nil || owner != nil {
			t.Fatalf("reclaimed owner %v err %v", owner, err)
		}
		first = platformState("")
		code = "test-code-" + first
		req("POST", claim, claimBody(first, code), 200)
		call(customer, "POST", tenantClaim, claimBody(tenantState(), code), 40003)
		// Two fresh platform states race for one browser claim; both can read the exchange memo.
		one, two := platformState(""), platformState("")
		code = "test-code-" + one
		responses := make(chan *httptest.ResponseRecorder, 2)
		for _, st := range []string{one, two} {
			go func() { responses <- doWithCookie(r, "POST", base+claim, claimBody(st, code), operator) }()
		}
		winners, spent := 0, 0
		for range 2 {
			got := decode(t, <-responses)
			if got.Code == 200 {
				winners++
			}
			if got.SubCode == 40003 {
				spent++
			}
		}
		if winners != 1 || spent != 1 {
			t.Fatalf("winners=%d spent=%d", winners, spent)
		}
	}
	for _, body := range []string{`{}`, `null`, `{"tenant_id":2}`, `{"tenant_id":"0"}`} {
		req("PUT", move, body, 400)
	}
	req("GET", "/authorizers?tenant_id=bad", "", 400)
	req("GET", "/platform/auth-url?redirect_uri=https://admin.example&tenant_id=9223372036854775807", "", 40401)
	raw := req("GET", "/authorizers?tenant_id=none", "", 200)
	if !strings.Contains(string(raw), app) || !strings.Contains(string(raw), `"tenant_id":null`) {
		t.Fatalf("unbound result %s", raw)
	}
	body := freshClaim("&tenant_id=" + tidA)
	call(secondOperator, "POST", base+claim, body, 40003)
	req("POST", claim, body, 40003)
	body = freshClaim("&tenant_id=" + tidA)
	claimCtx, cancelClaim := context.WithCancel(ctx)
	defer cancelClaim()
	reg.afterExchange = cancelClaim
	request := httptest.NewRequestWithContext(claimCtx, "POST", base+claim, strings.NewReader(body))
	request.AddCookie(operator)
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	r.ServeHTTP(response, request)
	if e := decode(t, response); e.Code != 200 || claimCtx.Err() == nil {
		t.Fatalf("claim after disconnect: %s", response.Body)
	}
	reg.afterExchange = nil
	req("POST", claim, body, 40003)
	req("POST", claim, freshClaim(""), 200)
	raw = req("GET", "/authorizers?tenant_id="+tidA, "", 200)
	if !strings.Contains(string(raw), fmt.Sprintf(`"tenant_id":%q`, tidA)) || !strings.Contains(string(raw), a.Name) {
		t.Fatal(string(raw))
	}
	for _, suffix := range []string{"none", tidB} {
		if strings.Contains(string(req("GET", "/authorizers?tenant_id="+suffix, "", 200)), app) {
			t.Fatal(suffix)
		}
	}
	event := &callback.Event{Source: callback.SourceAuthorizer, AuthorizerAppID: app, TenantID: &a.ID, MsgType: "text", IdempotencyKey: "p5-ownership-replay", RawEncrypted: "test-cipher", Payload: []byte(`{"Content":"historical-payload"}`), ReceivedAt: time.Now()}
	if _, err := reg.events.InsertOrReclaim(ctx, event); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM callback_event WHERE id=?", event.ID) })
	eventPath := fmt.Sprintf("/callback-events/%d", event.ID)
	if err := tenants.SetStatus(ctx, b.ID, tenant.StatusDisabled); err != nil {
		t.Fatal(err)
	}
	conflictingState := platformState("&tenant_id=" + tidB)
	conflictingCode := "test-conflict-" + conflictingState
	req("POST", claim, claimBody(conflictingState, conflictingCode), 40907)
	req("POST", claim, claimBody(platformState("&tenant_id="+tidA), conflictingCode), 40003)
	testdb.Exec(t, db, "INSERT INTO member_authorizer(id,tenant_id,account_id,authorizer_appid,created_at,updated_at) VALUES(-50919,?,?,?,NOW(6),NOW(6))", a.ID, owner.ID, app)
	testdb.Exec(t, db, "INSERT INTO authorizer_endpoint(id,authorizer_appid,url,secret_enc,created_at,updated_at) VALUES(-50919,?,'https://example.test','unused',NOW(6),NOW(6))", app)
	req("PUT", move, fmt.Sprintf(`{"tenant_id":%q}`, tidB), 200)
	for _, table := range []string{"member_authorizer", "authorizer_endpoint"} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE authorizer_appid=?", app).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s count %d err %v", table, count, err)
		}
	}
	req("POST", claim, freshClaim("&tenant_id="+tidB), 200)
	req("POST", "/authorizers/"+app+"/token/refresh", "", 200)
	req("PUT", "/authorizers/"+app+"/endpoint", `{"url":"https://private-example.test/example"}`, 200)
	req("POST", "/platform"+eventPath+"/replay", "", 200)
	reg.replayer.err = errors.New("fake delivery unavailable")
	req("POST", "/platform"+eventPath+"/replay", "", 40915)
	req("PUT", move, `{"tenant_id":null}`, 200)
	req("PUT", move, fmt.Sprintf(`{"tenant_id":%q}`, tidB), 200)
	customerData := func(tid, path string) string {
		t.Helper()
		return string(call(customer, "GET", "/api/v1/tenants/"+tid+path, "", 200))
	}
	rawA := customerData(tidA, "/oplog?authorizer_appid="+app)
	for _, value := range []string{"平台运营（p5-ownership-op）", "platform.ownership.move", fmt.Sprintf(`"previous_tenant_id":%q`, tidA), fmt.Sprintf(`"current_tenant_id":%q`, tidB)} {
		if !strings.Contains(rawA, value) {
			t.Fatalf("missing %s in %s", value, rawA)
		}
	}
	if strings.Contains(rawA, "callback.replay") || strings.Contains(rawA, "token.refresh") || strings.Contains(rawA, "test-private-code") {
		t.Fatal(rawA)
	}
	if err := tenants.SetStatus(ctx, b.ID, tenant.StatusActive); err != nil {
		t.Fatal(err)
	}
	rawB := customerData(tidB, "/oplog?authorizer_appid="+app)
	if strings.Contains(rawB, testEndpointSecret) || strings.Contains(rawB, "private-example.test") || strings.Count(rawB, "callback.replay") != 2 || !strings.Contains(rawB, "40915") || strings.Contains(rawB, "historical-payload") || !strings.Contains(rawB, "token.refresh") || !strings.Contains(rawB, `"previous_tenant_id":null`) {
		t.Fatal(rawB)
	}

	if !strings.Contains(string(req("GET", "/platform"+eventPath, "", 200)), "historical-payload") {
		t.Fatal("platform lost historical event")
	}

	// Older events can have no tenant snapshot. Resolve normal authorizer messages
	// against their current owner; a contradictory signed payload stays platform-only.
	reg.replayer.err = nil
	for _, tc := range []struct {
		name, payload string
		visible       bool
	}{
		{"missing", `{"Content":"legacy"}`, true},
		{"matching", fmt.Sprintf(`{"AuthorizerAppid":%q}`, app), true},
		{"mismatch", `{"AuthorizerAppid":"p5-other-app"}`, false},
	} {
		legacy := &callback.Event{Source: callback.SourceAuthorizer, AuthorizerAppID: app, MsgType: "text", IdempotencyKey: "p5-legacy-" + tc.name, RawEncrypted: "fake-cipher", Payload: []byte(tc.payload), ReceivedAt: time.Now()}
		if _, err := reg.events.InsertOrReclaim(ctx, legacy); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM callback_event WHERE id=?", legacy.ID) })
		req("POST", fmt.Sprintf("/platform/callback-events/%d/replay", legacy.ID), "", 200)
		if reg.replayer.lastEventID != legacy.ID {
			t.Fatalf("%s: replay did not execute", tc.name)
		}
		marker := fmt.Sprintf(`"event_id":"%d"`, legacy.ID)
		if strings.Contains(customerData(tidB, "/oplog"), marker) != tc.visible || strings.Contains(customerData(tidA, "/oplog"), marker) {
			t.Errorf("%s: incorrect replay audit visibility", tc.name)
		}
		if !tc.visible {
			var count int
			err := db.QueryRow(`SELECT COUNT(*) FROM operation_log WHERE actor_name='p5-ownership-op'
    AND action='callback.replay' AND result=1 AND tenant_id IS NULL AND detail->>'$.event_id'=?`, fmt.Sprint(legacy.ID)).Scan(&count)
			if err != nil || count != 1 {
				t.Errorf("mismatch should have a platform-only audit: count=%d err=%v", count, err)
			}
		}
	}

	const templates = "/platform/templates"
	const vis = templates + "/9754321/visibility"
	list := func() map[string]any {
		t.Helper()
		return decodeMap(t, req("GET", templates+"?template_type=1", "", 200))["items"].([]any)[0].(map[string]any)
	}
	if p := list(); p["visibility"] != float64(2) || len(p["tenant_ids"].([]any)) != 0 {
		t.Fatal(p)
	}
	req("PUT", vis, `{}`, 400)
	req("PUT", vis, `{"visibility":2,"tenant_ids":[7]}`, 400)
	req("PUT", vis, fmt.Sprintf(`{"visibility":2,"tenant_ids":[%q]}`, tidA), 200)
	if p := list(); fmt.Sprint(p["tenant_ids"]) != "["+tidA+"]" {
		t.Fatal(p)
	}
	if !strings.Contains(customerData(tidA, "/templates"), "9754321") || strings.Contains(customerData(tidB, "/templates"), "9754321") {
		t.Fatal("private template visibility")
	}
	req("PUT", vis, `{"visibility":1,"tenant_ids":["ignored"]}`, 200)
	if p := list(); p["visibility"] != float64(1) || len(p["tenant_ids"].([]any)) != 0 {
		t.Fatal(p)
	}
	if !strings.Contains(customerData(tidB, "/templates"), "9754321") {
		t.Fatal("common template hidden")
	}
	req("PUT", vis, fmt.Sprintf(`{"visibility":2,"tenant_ids":[%q]}`, tidB), 200)
	reg.mpdev.deleteErr = &wxopen.APIError{ErrCode: 1, ErrMsg: "test"}
	req("DELETE", templates+"/9754321", "", 40005)
	if p := list(); fmt.Sprint(p["tenant_ids"]) != "["+tidB+"]" {
		t.Fatal(p)
	}
	reg.mpdev.deleteErr = nil
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	reg.mpdev.afterDelete = cancel
	del := httptest.NewRequestWithContext(requestCtx, "DELETE", base+templates+"/9754321", nil)
	del.AddCookie(operator)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, del)
	if e := decode(t, w); e.Code != 200 || requestCtx.Err() == nil {
		t.Fatalf("delete after disconnect: %s", w.Body)
	}
	for _, table := range []string{"template_visibility", "template_tenant"} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE template_id=?", templateID).Scan(&count); err != nil || count != 0 {
			t.Fatal(table, count, err)
		}
	}
}
