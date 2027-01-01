package adminapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
)

const screenshotPrefix = "/api/admin/v1/authorizers/" + mpAppID
const screenshotPath = screenshotPrefix + "/versions/9007199254740993/audits/9007199254740995/screenshots"

func TestScreenshotRoutes(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})
	if got := decode(t, doAnon(r, "GET", screenshotPath, "")); got.Code != 401 {
		t.Fatalf("anonymous: %+v", got)
	}
	for _, tc := range []struct{ method, suffix, body string }{
		{"GET", "?media_id=bad", ""}, {"GET", "", `{"file_id":"1"}`},
		{"POST", "/ensure", `{"media_id":"bad"}`}, {"POST", "/1/retry", `{"url":"https://example.com"}`},
		{"POST", "/ensure", `{} {}`}, {"POST", "/0/retry", `{}`}, {"POST", "/-1/retry", `{}`},
	} {
		if got := decode(t, doAuthed(r, tc.method, screenshotPath+tc.suffix, tc.body)); got.Code != 400 {
			t.Errorf("%+v: %+v", tc, got)
		}
	}
	req := httptest.NewRequest("POST", screenshotPath+"/ensure", strings.NewReader("{}"))
	req.AddCookie(&http.Cookie{Name: adminsession.CookieAdmin, Value: testAdminSessionID})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if got := decode(t, w); got.Code != 400 {
		t.Fatalf("unprotected write: %+v", got)
	}
}

func TestScreenshotCounts(t *testing.T) {
	bound := time.Unix(100, 0)
	v := mpversion.Version{ID: 8, AuthorizerAppID: mpAppID, Stage: mpversion.StageAuditFail, AuditID: 9, AuditScreenshot: "A||a|A", AuditEvidence: mpversion.AuditEvidence{AuditEvidenceID: 9, AuditTenantID: 7, AuditBoundAt: &bound, AuditSubmittedAt: 105}}
	stale, unverified := v, v
	stale.ID, stale.AuditID = 10, 11
	unverified.ID, unverified.AuditScreenshotUnverified = 12, true
	binding := mpversion.ScreenshotBinding{TenantID: 7, BoundAt: bound}
	calls := 0
	svc := mpdev.NewService(mpdev.Deps{ScreenshotBinding: func(context.Context, string) (mpversion.ScreenshotBinding, error) { calls++; return binding, nil }})
	r := mpRouterWith(t, &fakeMPDev{ScreenshotService: svc, versions: []*mpversion.Version{&v, &stale, &unverified}, slots: &mpdev.Slots{Trial: &v}})
	for _, path := range []string{"/versions", "/audits", "/slots"} {
		for _, want := range []float64{2, 0} {
			binding.BoundAt = bound
			if want == 0 {
				binding.BoundAt = bound.Add(time.Second)
			}
			calls = 0
			e := decode(t, doAuthed(r, "GET", screenshotPrefix+path, ""))
			var data struct {
				Items []map[string]any
				Trial map[string]any
			}
			if err := json.Unmarshal(e.Data, &data); err != nil || calls != 1 {
				t.Fatalf("%s calls=%d err=%v", path, calls, err)
			}
			if path == "/slots" {
				data.Items = []map[string]any{data.Trial}
			} else if len(data.Items) != 3 {
				t.Fatal("missing versions")
			}
			for i, row := range data.Items {
				count := want
				if i > 0 {
					count = 0
				}
				if row["audit_screenshot_count"] != count || row["audit_screenshot"] != "A||a|A" {
					t.Fatalf("%s row %d: %+v", path, i, row)
				}
			}
		}
	}
}

type screenshotFiles struct {
	mpdev.ScreenshotFiles
	sign func(int64, string)
}

func (f screenshotFiles) BrowserURLs(_ context.Context, id int64, dir string) (string, string, error) {
	if id == 43 {
		return "partial-preview", "partial-fetch", context.DeadlineExceeded
	}
	f.sign(id, dir)
	return "preview", "fetch", nil
}

func TestScreenshotURLs(t *testing.T) {
	const versionID, auditID = 9007199254740993, 9007199254740995
	bound := time.Unix(100, 0)
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		m.ExpectClose()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	repo := mpversion.NewRepository(db, nil)
	mc := cache.NewLocal()
	logout := false
	signs := 0
	svc := mpdev.NewService(mpdev.Deps{Screenshots: repo, ScreenshotBinding: repo.ScreenshotBinding, ScreenshotFiles: func(context.Context) (mpdev.ScreenshotFiles, error) {
		return screenshotFiles{sign: func(id int64, dir string) {
			if id != 42 || dir != "wxcp-mp-audit/9007199254740993/9007199254740995" {
				t.Fatalf("wrong file %d %s", id, dir)
			}
			signs++
			if logout {
				if err := adminsession.NewStore(mc, testAdminSessionPrefix, adminsession.TTLAdmin).DestroyAdmin(t.Context(), testAdminSessionID); err != nil {
					t.Fatal(err)
				}
			}
		}}, nil
	}})
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, approvalCache: mc, mpdev: &fakeMPDev{ScreenshotService: svc}})
	expectVersion := func(id int64, current time.Time) {
		rows := sqlmock.NewRows(strings.Fields("id app stage audit raw evidence tenant bound submitted current current_bound"))
		if id == versionID {
			rows.AddRow(versionID, mpAppID, "audit_fail", auditID, "A|a|A|b", auditID, 7, bound, 105, 7, current)
		}
		m.ExpectQuery("SELECT v.id,.*FROM mp_version").WithArgs(id).WillReturnRows(rows)
	}
	expectStates := func() {
		expectVersion(versionID, bound)
		m.ExpectQuery("SELECT .* FROM mp_audit_screenshot WHERE").WithArgs(mpAppID, versionID, auditID).WillReturnRows(sqlmock.NewRows(strings.Fields("id app media position tenant bound status file last_retry")).
			AddRow(23, mpAppID, "a", 2, 7, bound, "failed", 0, nil).AddRow(22, mpAppID, "A", 1, 7, bound, "ready", 42, nil))
	}
	for _, tc := range []struct {
		path    string
		id      int64
		current time.Time
	}{
		{strings.Replace(screenshotPath, "/9007199254740993/", "/8/", 1), 8, bound},
		{strings.Replace(screenshotPath, "/9007199254740995/", "/9/", 1), versionID, bound},
		{strings.Replace(screenshotPath, mpAppID, "wxother", 1), versionID, bound},
		{screenshotPath, versionID, bound.Add(time.Second)},
	} {
		expectVersion(tc.id, tc.current)
		if got := decode(t, doAuthed(r, "GET", tc.path, "")); got.Code != 404 || signs != 0 {
			t.Fatalf("invalid scope: %+v", got)
		}
	}
	expectStates()
	if got := decode(t, doAuthed(r, "POST", screenshotPath+"/4/retry", "{}")); got.Code != 400 || signs != 0 {
		t.Fatalf("invalid position: %+v", got)
	}
	for _, tc := range []struct {
		position string
		last     any
		code     int
	}{
		{"1", nil, 400}, {"2", time.Now().Add(-45 * time.Second), 429}, {"2", time.Now().Add(-61 * time.Second), 200},
	} {
		expectVersion(versionID, bound)
		m.ExpectQuery("SELECT .* FROM mp_audit_screenshot WHERE").WithArgs(mpAppID, versionID, auditID).WillReturnRows(sqlmock.NewRows(strings.Fields("id app media position tenant bound status file last_retry")).
			AddRow(23, mpAppID, "a", 2, 7, bound, "failed", 0, tc.last))
		if tc.code == 200 {
			m.ExpectBegin()
			expectVersion(versionID, bound)
			m.ExpectExec(`UPDATE mp_audit_screenshot SET status='pending',attempts=0,.*WHERE id=\? AND status='failed'.*last_retry_at IS NULL OR last_retry_at<=\?`).
				WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), 23, mpAppID, versionID, auditID, "a", 2, 7, bound, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectCommit()
			expectVersion(versionID, bound)
			m.ExpectQuery("SELECT .* FROM mp_audit_screenshot WHERE").WithArgs(mpAppID, versionID, auditID).WillReturnRows(sqlmock.NewRows(strings.Fields("id app media position tenant bound status file last_retry")).
				AddRow(23, mpAppID, "a", 2, 7, bound, "pending", 0, time.Now()))
		}
		if got := decode(t, doAuthed(r, "POST", screenshotPath+"/"+tc.position+"/retry", "{}")); got.Code != tc.code || signs != 0 || tc.code == 200 && !strings.Contains(string(got.Data), "pending") {
			t.Fatalf("retry: %+v", got)
		}
	}
	for _, method := range []string{"GET", "POST", "POST"} {
		path, body := screenshotPath, ""
		expectStates()
		if method == "POST" {
			path, body = path+"/ensure", "{}"
			expectVersion(versionID, bound)
			for _, id := range []string{"A", "a", "b"} {
				digest := sha256.Sum256([]byte(id))
				m.ExpectQuery("SELECT media_id FROM mp_audit_screenshot").WithArgs(mpAppID, versionID, auditID, digest[:]).WillReturnRows(sqlmock.NewRows([]string{"media_id"}).AddRow(id))
			}
		}
		expectVersion(versionID, bound)
		expectVersion(versionID, bound)
		w := doAuthed(r, method, path, body)
		e := decode(t, w)
		var data struct{ Items []map[string]any }
		if err := json.Unmarshal(e.Data, &data); err != nil || len(data.Items) != 3 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: %+v %v", method, e, err)
		}
		for i, want := range []string{"ready", "failed", "pending"} {
			item := data.Items[i]
			if item["position"] != float64(i+1) || item["status"] != want || i > 0 && len(item) != 2 || i == 0 && (len(item) != 4 || item["preview_url"] != "preview" || item["fetch_url"] != "fetch") {
				t.Fatalf("item %d: %+v", i, item)
			}
		}
	}
	expectStates()
	expectVersion(versionID, bound)
	expectVersion(versionID, bound.Add(time.Second))
	w := doAuthed(r, "GET", screenshotPath, "")
	if got := decode(t, w); got.Code != 404 || strings.Contains(w.Body.String(), "preview") || signs != 4 {
		t.Fatalf("revoked during signing: %+v signs=%d", got, signs)
	}
	expectVersion(versionID, bound)
	m.ExpectQuery("SELECT .* FROM mp_audit_screenshot WHERE").WithArgs(mpAppID, versionID, auditID).WillReturnRows(sqlmock.NewRows(strings.Fields("id app media position tenant bound status file last_retry")).
		AddRow(22, mpAppID, "A", 1, 7, bound, "ready", 43, nil).AddRow(23, mpAppID, "a", 2, 7, bound, "ready", 42, nil))
	for range 4 {
		expectVersion(versionID, bound)
	}
	partial := decode(t, doAuthed(r, "GET", screenshotPath, ""))
	var data struct{ Items []map[string]any }
	if err := json.Unmarshal(partial.Data, &data); err != nil || partial.Code != 200 || len(data.Items) != 3 ||
		data.Items[0]["status"] != "ready" || len(data.Items[0]) != 2 || data.Items[1]["preview_url"] != "preview" || data.Items[1]["fetch_url"] != "fetch" {
		t.Fatalf("single signing failure: %+v %v", partial, err)
	}
	logout = true
	expectStates()
	expectVersion(versionID, bound)
	expectVersion(versionID, bound)
	w = doAuthed(r, "GET", screenshotPath, "")
	if got := decode(t, w); got.Code != 404 || strings.Contains(w.Body.String(), "preview") || signs != 6 {
		t.Fatalf("logout during signing: %+v signs=%d", got, signs)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
