package adminapi_test

import (
	"net/http"
	"testing"
)

func TestTenantOperationsRequireAdmin(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true})
	for _, tc := range []struct{ method, path string }{
		{"GET", "/tenants"}, {"POST", "/tenants"}, {"GET", "/tenants/1"}, {"PATCH", "/tenants/1"},
		{"PUT", "/tenants/1/developer-mode"},
		{"GET", "/platform/sms-providers"}, {"PUT", "/platform/sms-providers"}, {"GET", "/accounts"}, {"PATCH", "/accounts/1"}, {"GET", "/platform/settings"}, {"PUT", "/platform/settings"},
		{"POST", "/accounts/1/phone"},
		{"GET", "/platform/system-settings"}, {"PATCH", "/platform/system-settings/gfs_app_secret"},
		{"POST", "/platform/public-site/upload-token"}, {"POST", "/platform/public-site/upload-confirm"},
		{"GET", "/platform/file-storage"}, {"PUT", "/platform/file-storage"}, {"POST", "/platform/file-storage/test"},
		{"GET", "/platform/public-site/cases"}, {"POST", "/platform/public-site/cases"},
		{"PUT", "/platform/public-site/cases/1"}, {"PUT", "/platform/public-site/cases/1/published"},
		{"PUT", "/platform/public-site/cases/order"},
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

func TestCaseRequestRejectsInvalidIDAndMissingFields(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "", "{}"}, {"PUT", "/-1", "{}"}, {"PUT", "/1/published", "{}"}, {"PUT", "/1/published", `{"published":"true"}`},
		{"PUT", "/order", `{"ids":[1]}`}, {"PUT", "/order", `{"ids":["0"]}`}, {"PUT", "/order", `{}`},
	} {
		w := doAuthed(r, tc.method, "/api/admin/v1/platform/public-site/cases"+tc.path, tc.body)
		assertSub(t, decode(t, w), 40000)
	}
}

func TestDeveloperModeRequiresBoolean(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
	for _, body := range []string{"{}", `{"developer_mode":null}`, `{"developer_mode":1}`} {
		w := doAuthed(r, http.MethodPut, "/api/admin/v1/tenants/1/developer-mode", body)
		assertSub(t, decode(t, w), 40000)
	}
}
