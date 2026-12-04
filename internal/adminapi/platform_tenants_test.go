package adminapi_test

import "testing"

func TestTenantOperationsRequireAdmin(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true})
	for _, tc := range []struct{ method, path string }{
		{"GET", "/tenants"}, {"POST", "/tenants"}, {"GET", "/tenants/1"}, {"PATCH", "/tenants/1"},
		{"GET", "/platform/sms-providers"}, {"PUT", "/platform/sms-providers"}, {"GET", "/accounts"}, {"PATCH", "/accounts/1"}, {"GET", "/platform/settings"}, {"PUT", "/platform/settings"},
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
