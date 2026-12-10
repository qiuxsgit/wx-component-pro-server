package adminapi_test

import (
	"net/http"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
)

func TestAIAgentAdminRoutes(t *testing.T) {
	invalid := newTestRouter(t, testEnv{initialized: true, loggedIn: true, adminRole: adminuser.Role("invalid")})
	const base = "/api/admin/v1/platform/"
	for _, path := range []string{"ai-agents", "ai-assets/persona", "ai-providers", "ai-providers/1/models", "ai-model-prices/billing"} {
		if got := decode(t, doAuthed(invalid, http.MethodGet, base+path, "")).Code; got != http.StatusForbidden {
			t.Fatalf("unsupported role %s: %d", path, got)
		}
	}
	router := newTestRouter(t, testEnv{initialized: true, loggedIn: true, adminRole: adminuser.RoleAdmin})
	for _, path := range []string{"ai-models/active", "ai-agent/model", "ai-agent/prompts/-1"} {
		if got := decode(t, doAuthed(router, http.MethodPut, base+path, "{}")).Code; got != http.StatusConflict {
			t.Fatalf("legacy write %s: %d", path, got)
		}
	}
}
