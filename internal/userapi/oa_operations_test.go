package userapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/middleware"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func TestOAOperations(t *testing.T) {
	f := newFixture(t)
	session := f.loginSMS(t).Value
	profiles := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1, FuncIDs: []int{11}}, binding: "current"}
	scopes := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}
	r := gin.New()
	r.Use(middleware.RequestID())
	resolve := func(ctx context.Context, _ oaedit.AgentRole) (oaedit.AgentRuntime, error) {
		prompts, err := testAIPrompts(ctx)
		model := aiTestModel(func(_ context.Context, _, _ string, emit func(string) error) error { return emit("正文") })
		return oaedit.AgentRuntime{Model: model, Prompts: prompts}, err
	}
	api := New(Deps{Accounts: f.accounts, Management: scopes, Ownership: scopes, Cache: f.cache, Sessions: usersession.NewStore(f.sessionCache), OfficialAI: resolve, Oplog: f.logs,
		OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: profiles, Origins: testConsoleOrigins}})
	session = testOAReference(t, api, session)
	api.Register(r.Group("/api/v1"))
	const account = "/tenants/1/authorizers/wx_a"
	const caps = "/tenants/1"
	in := map[string]any{"tenant_id": "1", "appid": "wx_a", "session": session, "binding": "current"}
	request := func(method, path string) func() *httptest.ResponseRecorder {
		t.Helper()
		in["method"], in["path"] = method, path
		body, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		const endpoint = "/api/v1/internal/oa/operations"
		signed := httptest.NewRequest("POST", endpoint, bytes.NewReader(body))
		if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(signed, body); err != nil {
			t.Fatal(err)
		}
		return func() *httptest.ResponseRecorder {
			req := httptest.NewRequest("POST", endpoint, bytes.NewReader(body))
			req.Header = signed.Header.Clone()
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			return w
		}
	}
	check := func(w *httptest.ResponseRecorder, want int) {
		t.Helper()
		var out response
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Code != want || w.Header().Get("Set-Cookie") != "" {
			t.Fatalf("want %d, got HTTP %d: %s", want, w.Code, w.Body)
		}
	}
	scopes.role = tenantperm.RoleOwner
	get := request("GET", caps)
	w := get()
	check(w, 200)
	if !strings.Contains(w.Body.String(), `"permissions"`) {
		t.Fatal(w.Body.String())
	}
	check(get(), 401)
	scopes.role = tenantperm.RoleUser
	for _, suffix := range []string{"/content/capabilities", "/content/platform-drafts", "/menu/drafts", "/auto-reply"} {
		check(request("GET", account+suffix)(), 403)
	}
	for _, path := range []string{
		"/tenants/2", "/tenants/1/members", "/tenants/1/projects/2/profile",
		account + "/oa-entry", account + "/funcinfo", account + "/content/../endpoint",
		account + "/content%2fcapabilities", "/tenants/1/authorizers/wx_b/content/capabilities",
		"https://invalid.example" + caps,
	} {
		t.Run(path, func(t *testing.T) { check(request("GET", path)(), 403) })
	}
	check(request("POST", account+"/endpoint/secret")(), 403)
	check(request("GET", account+"/endpoint")(), 403)
	check(request("PUT", "/tenants/1/projects/1/nodes/1")(), 403)
	for _, binding := range []string{"", "former"} {
		in["binding"] = binding
		check(request("GET", caps)(), 403)
	}
	in["binding"] = "current"
	in["session"] = "expired"
	check(request("GET", caps)(), 401)
	in["session"] = session
	scopes.assigned = false
	check(request("GET", caps)(), 404)
	check(request("GET", "/tenants/1")(), 404)
	scopes.assigned = true
	const cancel = account + "/ai/questions/task"
	check(request("DELETE", cancel)(), 403)
	scopes.granted = true
	in["headers"] = map[string]string{"X-Forwarded-For": "203.0.113.9", "X-Request-ID": "spoofed"}
	w = request("DELETE", cancel)()
	check(w, 200)
	last := f.logs.rows[len(f.logs.rows)-1]
	if last.RequestID == "" || last.RequestID != w.Header().Get("X-Request-ID") || last.RequestID == "spoofed" || last.IP == "203.0.113.9" {
		t.Fatalf("unexpected audit source %+v", last)
	}
	if last.Actor.ID == 0 || last.Action != "oa.ai.cancel" || last.Target.AppID != "wx_a" || last.Result != oplog.ResultSuccess {
		t.Fatalf("missing audit %+v", last)
	}
	in["headers"] = map[string]string{"Content-Type": "application/json", "Accept": "text/event-stream"}
	in["body"] = []byte(`{"operation":"write","instruction":"写一段"}`)
	w = request("POST", account+"/ai")()
	if !w.Flushed || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(w.Body.String(), "正文") || !strings.Contains(w.Body.String(), `"type":"done"`) {
		t.Fatalf("SSE: %s", w.Body)
	}
}
