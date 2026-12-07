package adminapi_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDashboardRequiresSessionAndValidRange(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
	const path = "/api/admin/v1/platform/dashboard"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	if got := decode(t, w).Code; got != http.StatusUnauthorized {
		t.Fatalf("dashboard without a session: %d, want 401", got)
	}
	for _, query := range []string{"?days=0", "?days=8", "?days=year"} {
		if got := decode(t, doAuthed(r, http.MethodGet, path+query, "")).Code; got != http.StatusBadRequest {
			t.Fatalf("dashboard %q: %d, want 400", query, got)
		}
	}
}

func TestDashboardManagementNoLongerRegistersAuthorization(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
	for _, route := range r.Routes() {
		switch route.Path {
		case "/api/admin/v1/platform/auth-url", "/api/admin/v1/platform/authorizers/claim":
			t.Errorf("retired management route %s still registered", route.Path)
		}
	}
}
