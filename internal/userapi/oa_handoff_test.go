package userapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
	"github.com/gin-gonic/gin"
)

func TestOAHandoff(t *testing.T) {
	f := newFixture(t)
	cookie := f.loginSMS(t)
	sessions := usersession.NewStore(f.sessionCache)
	stores := &oaTestStores{row: authorizer.Profile{AppID: "wx_a", AccountType: 1, AuthStatus: 1}, binding: "original"}
	const console = "https://console.example.com"
	const origin = "https://oa.example.com"
	path := "/tenants/1/authorizers/wx_a/oa-entry"
	f.router = gin.New()
	origins := platformsetting.ConsoleOrigins{Console: console, OA: origin}
	api := New(Deps{Accounts: f.accounts, Management: stores, Ownership: stores, Cache: f.cache, Oplog: f.logs, Sessions: sessions, OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores, Origins: func(context.Context) (platformsetting.ConsoleOrigins, error) { return origins, nil }}})
	api.Register(f.router.Group("/api/v1"))
	state, verifier := strings.Repeat("a", 64), strings.Repeat("b", 64)
	callRaw := func(endpoint, from string, raw []byte) response {
		req := httptest.NewRequest("POST", "/api/v1"+endpoint, strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		if from != "" {
			req.AddCookie(cookie)
			req.Header.Set("Origin", from)
			req.Header.Set("X-Workspace-Request", "1")
		} else if err := accesskey.NewSigner(testOAKey, testOASecret).Sign(req, raw); err != nil {
			t.Error(err)
			return response{}
		}
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		var res response
		if json.Unmarshal(w.Body.Bytes(), &res) != nil {
			t.Errorf("%s: %d", endpoint, w.Code)
		}
		return res
	}
	call := func(endpoint, from string, body map[string]string) response {
		raw, _ := json.Marshal(body)
		return callRaw(endpoint, from, raw)
	}
	valid := fmt.Sprintf(`{"page":"content/records","state":"%s","challenge":"%s"}`, state, verifier)
	for _, tc := range []struct{ query, extra string }{
		{"?view=records", ""},
		{"?", ""},
		{"", `{"view":"records"}`},
		{"", "invalid"},
	} {
		if r := callRaw(path+tc.query, console, []byte(valid+tc.extra)); r.Code != 400 {
			t.Errorf("query %q trailing %q: got %d want 400", tc.query, tc.extra, r.Code)
		}
	}
	page := "docs"
	issue := func(from string) response {
		return call(path, from, map[string]string{"state": state, "page": page, "challenge": fmt.Sprintf("%x", sha256.Sum256([]byte(verifier)))})
	}
	if r := issue("https://untrusted.example.com"); r.Code != 403 {
		t.Fatalf("origin: %d", r.Code)
	}
	entry, _ := f.request(t, http.MethodGet, path, "", cookie)
	if !strings.Contains(string(entry.Data), origin) {
		t.Fatal("missing OA origin")
	}
	code := func() string {
		res := issue(console)
		var v struct {
			Code string `json:"code"`
		}
		if res.Code != 200 || json.Unmarshal(res.Data, &v) != nil || len(v.Code) != 64 {
			t.Fatalf("issue: %d", res.Code)
		}
		return v.Code
	}
	redeem := func(c, v string) response {
		return call("/internal/oa/handoff", "", map[string]string{"tenant_id": "1", "appid": "wx_a", "page": page, "state": state, "code": c, "verifier": v})
	}
	for _, invalid := range []string{"", console, "https://oa.example.net"} {
		origins.OA = invalid
		entry, _ = f.request(t, http.MethodGet, path, "", cookie)
		if call("/internal/oa/session", "", map[string]string{"tenant_id": "1", "appid": "wx_a", "session": cookie.Value}).Code != 401 {
			t.Errorf("accepted raw session for %q", invalid)
		}
		if !strings.Contains(string(entry.Data), `"enabled":false`) || issue(console).Code != 403 {
			t.Errorf("invalid origin %q enabled OA", origins.OA)
		}
	}
	origins.OA = origin
	for _, target := range []string{"content/drafts", "content/wechat-drafts", "content/materials", "content/records", "content/settings", "menu", "auto-reply", "editor", "fans", "analytics"} {
		page = target
		if r := redeem(code(), verifier); r.Code != 200 {
			t.Fatalf("%s: %d", page, r.Code)
		}
	}
	for _, invalid := range []string{"content", "content/unknown", "editor/other", "https://example.com"} {
		page = invalid
		if r := issue(console); r.Code != 400 {
			t.Fatalf("invalid page: %d", r.Code)
		}
	}
	if r := call(path, console, map[string]string{"page": "docs", "state": state, "challenge": verifier, "view": "records"}); r.Code != 400 {
		t.Errorf("accepted view: %d", r.Code)
	}
	page = "content/records"
	if r := call("/internal/oa/handoff", "", map[string]string{"tenant_id": "1", "appid": "wx_a", "state": state, "code": code(), "page": page, "verifier": verifier, "view": "records"}); r.Code != 403 {
		t.Errorf("redeemed with view: %d", r.Code)
	}
	page = "editor"
	anotherPage := code()
	page = "docs"
	if r := redeem(anotherPage, verifier); r.Code != 403 {
		t.Fatalf("changed page: %d", r.Code)
	}
	if r := redeem(code(), state); r.Code != 403 {
		t.Fatalf("wrong browser: %d", r.Code)
	}
	changed := code()
	origins.OA = "https://new.example.com"
	if r := redeem(changed, verifier); r.Code != 403 {
		t.Fatal("grant survived origin change")
	}
	entry, _ = f.request(t, http.MethodGet, path, "", cookie)
	if !strings.Contains(string(entry.Data), origins.OA) {
		t.Fatal("entry kept old origin")
	}
	origins.OA = origin
	stale := code()
	stores.binding = "reassigned"
	if r := redeem(stale, verifier); r.Code != 403 {
		t.Fatalf("reassigned: %d", r.Code)
	}
	c := code()
	out := make(chan response, 2)
	for range 2 {
		go func() { out <- redeem(c, verifier) }()
	}
	a, b := <-out, <-out
	if b.Code == 200 {
		a, b = b, a
	}
	if a.Code != 200 || b.Code != 403 {
		t.Fatalf("redeem/replay: %d,%d", a.Code, b.Code)
	}
	var ref struct {
		Session string `json:"session"`
	}
	if json.Unmarshal(a.Data, &ref) != nil || ref.Session == "" || ref.Session == cookie.Value {
		t.Fatal("not a separate reference")
	}
	session := func(v string) int {
		return call("/internal/oa/session", "", map[string]string{"tenant_id": "1", "appid": "wx_a", "session": v}).Code
	}
	if session(ref.Session) != 200 || session(cookie.Value) != 401 {
		t.Fatal("OA must only accept the reference")
	}
	operation := func(v string) int {
		return call("/internal/oa/operations", "", map[string]string{"tenant_id": "1", "appid": "wx_a", "session": v, "binding": stores.binding, "method": "GET", "path": "/tenants/1"}).Code
	}
	if operation(ref.Session) != 200 || operation(cookie.Value) != 401 {
		t.Fatal("operation must use the OA reference")
	}
	old := ref.Session
	if err := f.cache.Del(t.Context(), oaRefKey(origins, old)); err != nil {
		t.Fatal(err)
	}
	if session(old) != 401 {
		t.Fatal("expired handle accepted")
	}
	again := redeem(code(), verifier)
	if again.Code != 200 || json.Unmarshal(again.Data, &ref) != nil || ref.Session == old || session(old) != 401 || session(ref.Session) != 200 {
		t.Fatal("new handoff revived expired reference")
	}
	page = "workspace"
	if issue(console).Code != 400 {
		t.Fatal("workspace page allowed on account")
	}
	path = "/tenants/1/authorizers//oa-entry"
	if issue(console).Code == 200 {
		t.Fatal("empty appid on account route")
	}
	path = "/tenants/1/oa-entry"
	entry, _ = f.request(t, http.MethodGet, path, "", cookie)
	if !strings.Contains(string(entry.Data), origin) {
		t.Fatal("workspace unavailable")
	}
	page = "editor"
	if issue(console).Code != 400 {
		t.Fatal("account page without account")
	}
	stores.row = authorizer.Profile{}
	page = "workspace/calendar"
	grant := code()
	use := func(tid string) response {
		return call("/internal/oa/handoff", "", map[string]string{"tenant_id": tid, "page": page, "state": state, "code": grant, "verifier": verifier})
	}
	if use("2").Code != 403 {
		t.Fatal("cross workspace")
	}
	grant = code()
	result := use("1")
	if result.Code != 200 || json.Unmarshal(result.Data, &ref) != nil || use("1").Code != 403 {
		t.Fatal("workspace handoff or replay")
	}
	workspace := func() response {
		return call("/internal/oa/workspace-session", "", map[string]string{"tenant_id": "1", "session": ref.Session})
	}
	if res := workspace(); res.Code != 200 || !strings.Contains(string(res.Data), `"accounts":[]`) {
		t.Fatalf("empty workspace: %s", res.Data)
	}
	if call("/internal/oa/session", "", map[string]string{"tenant_id": "1", "session": ref.Session}).Code != 403 || call("/internal/oa/workspace-session", "", map[string]string{"tenant_id": "1", "appid": "wx_a", "session": ref.Session}).Code != 403 {
		t.Fatal("interchanged scope")
	}
	if err := sessions.Destroy(t.Context(), cookie.Value); err != nil {
		t.Fatal(err)
	}
	if session(ref.Session) != 401 || operation(ref.Session) != 401 || workspace().Code != 401 {
		t.Fatal("logout did not invalidate reference")
	}
}

func TestMiniLinkHandoff(t *testing.T) {
	if !validOAPage("mini-links", "wx1") || validOAPage("mini-links", "") {
		t.Fatal("mini-links requires an account")
	}
}
