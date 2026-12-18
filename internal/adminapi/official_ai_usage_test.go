package adminapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
)

func TestAIUsageRequiresPlatformRole(t *testing.T) {
	const base = "/api/admin/v1/platform/ai-usage"
	credits := aicredit.NewRepository(nil, nil)
	router := newTestRouter(t, testEnv{initialized: true, loggedIn: true, adminRole: adminuser.Role("invalid"), aiCredits: credits})
	for _, path := range []string{"", "/analysis", "/options", "/1"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, base+path, nil))
		if got := decode(t, w).Code; got != http.StatusUnauthorized {
			t.Fatalf("%s without session: %d", path, got)
		}
		if got := decode(t, doAuthed(router, http.MethodGet, base+path, "")).Code; got != http.StatusForbidden {
			t.Fatalf("%s role check: %d", path, got)
		}
	}
}

func TestAIUsageRejectsInvalidFilters(t *testing.T) {
	const base = "/api/admin/v1/platform/ai-usage"
	router := newTestRouter(t, testEnv{initialized: true, loggedIn: true, aiCredits: aicredit.NewRepository(nil, nil)})
	for _, path := range []string{"?start=2026-99-99", "?start=2025-01-01&end=2026-12-12", "?workspace_id=0",
		"?agent_id=none", "?source=other", "/analysis?group=day", "/options?start=2026-12-11&end=2026-12-10", "/-1"} {
		if got := decode(t, doAuthed(router, http.MethodGet, base+path, "")).Code; got != http.StatusBadRequest {
			t.Fatalf("%s invalid filters: %d", path, got)
		}
	}
}

func TestModelAccessRequiresOperator(t *testing.T) {
	const base = "/api/admin/v1/platform/ai-model-access"
	router := newTestRouter(t, testEnv{initialized: true, loggedIn: true, adminRole: adminuser.Role("invalid")})
	for _, path := range []string{base, base + "/1"} {
		if got := decode(t, doAuthed(router, http.MethodGet, path, "")).Code; got != http.StatusForbidden {
			t.Fatalf("role check %s: %d", path, got)
		}
	}
}
