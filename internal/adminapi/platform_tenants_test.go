package adminapi_test

import (
	"net/http"
	"testing"
)

func TestTenantOperationsRequireAdmin(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true})
	for _, tc := range []struct{ method, path string }{
		{"GET", "/tenants"}, {"POST", "/tenants"}, {"GET", "/tenants/1"}, {"PATCH", "/tenants/1"},
		{"GET", "/platform/sms-providers"}, {"PUT", "/platform/sms-providers"}, {"GET", "/accounts"}, {"PATCH", "/accounts/1"}, {"GET", "/platform/settings"}, {"PUT", "/platform/settings"},
		{"POST", "/accounts/1/phone"},
		{"GET", "/platform/system-settings"}, {"PATCH", "/platform/system-settings/gfs_app_secret"},
		{"POST", "/platform/public-site/upload-token"},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			w := do(r, tc.method, "/api/admin/v1"+tc.path, "{}")
			if w.Code != 200 {
				t.Fatalf("HTTP %d, want authenticated route", w.Code)
			}
			assertSub(t, decode(t, w), 40101)
		})
	}
}

func TestRevealAccountPhoneRejectsInvalidID(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
	w := doAuthed(r, http.MethodPost, "/api/admin/v1/accounts/-1/phone", "")
	assertSub(t, decode(t, w), 40000)
}
