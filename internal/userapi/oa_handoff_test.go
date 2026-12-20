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
	const path = "/tenants/1/authorizers/wx_a/oa-entry"
	f.router = gin.New()
	origins := platformsetting.ConsoleOrigins{Console: console, OA: origin}
	api := New(Deps{Accounts: f.accounts, Management: stores, Ownership: stores, Cache: f.cache, Oplog: f.logs, Sessions: sessions, OA: OAIntegration{Key: testOAKey, Secret: testOASecret, Profiles: stores, Platform: stores, Origins: func(context.Context) (platformsetting.ConsoleOrigins, error) { return origins, nil }}})
	api.Register(f.router.Group("/api/v1"))
	state, verifier := strings.Repeat("a", 64), strings.Repeat("b", 64)
	call := func(endpoint, from string, body map[string]string) response {
		raw, _ := json.Marshal(body)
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
	issue := func(from string) response {
		return call(path, from, map[string]string{"state": state, "page": "docs", "challenge": fmt.Sprintf("%x", sha256.Sum256([]byte(verifier)))})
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
		return call("/internal/oa/handoff", "", map[string]string{"tenant_id": "1", "appid": "wx_a", "page": "docs", "state": state, "code": c, "verifier": v})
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
	if err := sessions.Destroy(t.Context(), cookie.Value); err != nil {
		t.Fatal(err)
	}
	if session(ref.Session) != 401 {
		t.Fatal("logout did not invalidate reference")
	}
}
