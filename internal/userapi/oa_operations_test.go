package userapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/middleware"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type oaMaterialTokens struct{ officialcontent.TokenProvider }

func (oaMaterialTokens) Token(context.Context, string) (string, error) { return "test", nil }

func TestOAOperations(t *testing.T) {
	f := newFixture(t)
	session := f.loginSMS(t).Value
	wx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/material/get_material" {
			t.Errorf("unexpected WeChat operation %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "image/gif")
		_, _ = w.Write([]byte("GIF89a"))
	}))
	defer wx.Close()
	profiles := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1, FuncIDs: []int{11}}, binding: "current"}
	scopes := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}
	content := officialcontent.New(officialcontent.Deps{Profiles: profiles, Tokens: oaMaterialTokens{}, Wx: wxopen.NewClient(wxopen.WithBaseURL(wx.URL))})
	r := gin.New()
	r.Use(middleware.RequestID())
	resolve := func(ctx context.Context, _ oaedit.AgentRole) (oaedit.AgentRuntime, error) {
		prompts, err := testAIPrompts(ctx)
		model := aiTestModel(func(_ context.Context, _, _ string, emit func(string) error) error { return emit("正文") })
		return oaedit.AgentRuntime{Model: model, Prompts: prompts}, err
	}
	New(Deps{Accounts: f.accounts, Management: scopes, Ownership: scopes, Cache: f.cache, Sessions: usersession.NewStore(f.sessionCache), OfficialContent: content, OfficialAI: resolve, Oplog: f.logs,
		OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: profiles}}).Register(r.Group("/api/v1"))
	const account = "/tenants/1/authorizers/wx_a"
	const caps = account + "/content/capabilities"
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
	get := request("GET", caps)
	w := get()
	check(w, 200)
	if !strings.Contains(w.Body.String(), `"material":{"available":true}`) {
		t.Fatal(w.Body.String())
	}
	check(get(), 401)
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
	const cancel = account + "/content/ai/questions/task"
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
	in["headers"] = map[string]string{"Range": "bytes=1-3"}
	w = request("GET", account+"/content/materials/file?type=image&media_id=m")()
	if w.Code != 206 || w.Body.String() != "IF8" || w.Header().Get("Content-Range") != "bytes 1-3/6" {
		t.Fatalf("range: %d %s", w.Code, w.Body)
	}
	in["headers"] = map[string]string{"Content-Type": "application/json"}
	in["body"] = []byte(strings.Repeat(" ", 5000) + "{}")
	w = request("POST", account+"/content/drafts")()
	check(w, 400)
	if !strings.Contains(w.Body.String(), "每组草稿可保存") {
		t.Fatalf("payload did not reach validation: %s", w.Body)
	}

	in["headers"] = map[string]string{"Content-Type": "application/json", "Accept": "text/event-stream"}
	in["body"] = []byte(`{"operation":"write","instruction":"写一段"}`)
	w = request("POST", account+"/content/ai")()
	if !w.Flushed || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(w.Body.String(), "正文") || !strings.Contains(w.Body.String(), `"type":"done"`) {
		t.Fatalf("SSE: %s", w.Body)
	}
}
