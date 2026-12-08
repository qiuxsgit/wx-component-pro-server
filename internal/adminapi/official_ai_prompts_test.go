package adminapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func TestOfficialAIPromptsRequirePlatformSession(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
	const path = "/api/admin/v1/platform/ai-agent/prompts"
	for _, route := range []struct{ method, suffix string }{
		{http.MethodGet, ""},
		{http.MethodPost, "/rules"},
		{http.MethodPut, "/-1"},
		{http.MethodGet, "/-1/versions"},
		{http.MethodPost, "/-1/restore"},
	} {
		req := httptest.NewRequest(route.method, path+route.suffix, nil)
		req.AddCookie(&http.Cookie{Name: usersession.CookieName, Value: "workspace-session"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if code := decode(t, w).Code; code != http.StatusUnauthorized {
			t.Fatalf("%s %s returned code %d", route.method, route.suffix, code)
		}
	}

	invalid := newTestRouter(t, testEnv{initialized: true, loggedIn: true, adminRole: adminuser.Role("invalid")})
	w := doAuthed(invalid, http.MethodPut, path+"/-1", "{}")
	if code := decode(t, w).Code; code != http.StatusForbidden {
		t.Fatalf("session without a supported platform role: got %d, want 403", code)
	}
}
