package adminapi_test

import (
	"bytes"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/reconcile"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const mpAppID = "wxmini0001"

func TestMPPrivacyVersions(t *testing.T) {
	for _, tt := range []struct {
		query   string
		code    int
		version int
	}{
		{"", http.StatusOK, 2},
		{"?privacy_ver=1", http.StatusOK, 1},
		{"?privacy_ver=2", http.StatusOK, 2},
		{"?privacy_ver=3", http.StatusBadRequest, 0},
		{"?privacy_ver=", http.StatusBadRequest, 0},
	} {
		t.Run(tt.query, func(t *testing.T) {
			fake := &fakeMPDev{}
			router := mpRouterWith(t, fake)
			e := decode(t, doAuthed(router, http.MethodGet, "/api/admin/v1/authorizers/"+mpAppID+"/privacy"+tt.query, ""))
			if e.Code != tt.code || fake.lastPrivacyVersion != tt.version {
				t.Fatalf("code = %d, privacy_ver = %d; want %d, %d", e.Code, fake.lastPrivacyVersion, tt.code, tt.version)
			}
		})
	}
}

func TestMPPrivacyFileUpload(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		authed  bool
		code    int
	}{
		{"policy.txt", "补充说明", true, http.StatusOK},
		{"policy.pdf", "补充说明", true, http.StatusBadRequest},
		{"policy.txt", "", true, http.StatusBadRequest},
		{"large.txt", strings.Repeat("a", 100*1024+1), true, http.StatusBadRequest},
		{"policy.txt", "补充说明", false, http.StatusUnauthorized},
	} {
		t.Run(tc.name+"/"+http.StatusText(tc.code), func(t *testing.T) {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			part, err := form.CreateFormFile("file", tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write([]byte(tc.content)); err != nil {
				t.Fatal(err)
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/admin/v1/authorizers/"+mpAppID+"/privacy/file", &body)
			req.Header.Set("Content-Type", form.FormDataContentType())
			if tc.authed {
				req.AddCookie(&http.Cookie{Name: adminsession.CookieAdmin, Value: testAdminSessionID})
			}
			w := httptest.NewRecorder()
			mpRouterWith(t, &fakeMPDev{}).ServeHTTP(w, req)
			e := decode(t, w)
			if e.Code != tc.code {
				t.Fatalf("code = %d, want %d", e.Code, tc.code)
			}
			if tc.code == http.StatusOK && !strings.Contains(string(e.Data), `"ext_file_media_id":"file-1"`) {
				t.Errorf("data = %s", e.Data)
			}
		})
	}
}

func mpRouterWith(t *testing.T, fake *fakeMPDev) *gin.Engine {
	t.Helper()
	return newTestRouter(t, testEnv{initialized: true, loggedIn: true, mpdev: fake})
}

// [重要] 公众号访问小程序端点必须 400，不能静默返回空 ——
// 静默会让人以为"这个小程序没有版本"，而真相是它根本不是小程序（设计 §10）。
func TestMPRejectsOfficialAccountWith400(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{commitErr: mpdev.ErrNotMiniProgram})

	e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/authorizers/"+mpAppID+"/commit",
		`{"template_id":"7","user_version":"1.0"}`))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
	if !strings.Contains(e.Message, "不是小程序") {
		t.Errorf("message = %q，应说清是账号类型的问题", e.Message)
	}
}

// 微信明确回答的失败（APIError）要把 errcode 带出去：
// 没有它，"提审失败"四个字在微信几十种拒绝理由面前毫无用处。
func TestMPSurfacesWeixinErrCode(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{
		auditErr: &wxopen.APIError{ErrCode: 85085, ErrMsg: "audit limit reached"},
	})

	e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/authorizers/"+mpAppID+"/audit", `{}`))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
	if !strings.Contains(e.Message, "85085") {
		t.Errorf("message = %q，应含 errcode", e.Message)
	}
}

func TestMPBusinessConflictsMapTo409(t *testing.T) {
	tests := map[string]struct {
		fake   *fakeMPDev
		method string
		path   string
		body   string
	}{
		"没有体验版就提审": {
			&fakeMPDev{auditErr: mpdev.ErrNoTrialVersion}, http.MethodPost, "/audit", `{}`,
		},
		"已有进行中的审核": {
			&fakeMPDev{auditErr: mpdev.ErrAuditInProgress}, http.MethodPost, "/audit", `{}`,
		},
		"没有审核可撤回": {
			&fakeMPDev{withdrawErr: mpdev.ErrNoAuditing}, http.MethodDelete, "/audit", "",
		},
		"没有待发布版本": {
			&fakeMPDev{releaseErr: mpdev.ErrNoApprovedVersion}, http.MethodPost, "/release", `{"version_id":"1","audit_id":"2"}`,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			r := mpRouterWith(t, tc.fake)
			e := decode(t, doAuthed(r, tc.method,
				"/api/admin/v1/authorizers/"+mpAppID+tc.path, tc.body))
			if e.Code != http.StatusConflict {
				t.Fatalf("code = %d, want 409", e.Code)
			}
		})
	}
}

func TestMPRejectsBadAppID(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})

	e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers/bad!!appid/slots", ""))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
}

// template_id 以字符串收发（与本组其它 id 一致），并且必须校验。
func TestMPCommitValidatesTemplateID(t *testing.T) {
	for _, body := range []string{
		`{"user_version":"1.0"}`,
		`{"template_id":"","user_version":"1.0"}`,
		`{"template_id":"abc","user_version":"1.0"}`,
		`{"template_id":"-1","user_version":"1.0"}`,
	} {
		r := mpRouterWith(t, &fakeMPDev{})
		e := decode(t, doAuthed(r, http.MethodPost,
			"/api/admin/v1/authorizers/"+mpAppID+"/commit", body))
		if e.Code != http.StatusBadRequest {
			t.Errorf("body=%s code = %d, want 400", body, e.Code)
		}
	}
}

func TestMPCommitPassesInputThrough(t *testing.T) {
	fake := &fakeMPDev{}
	r := mpRouterWith(t, fake)

	e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/authorizers/"+mpAppID+"/commit",
		`{"template_id":"0","user_version":"2.1.0","user_desc":"改首页","ext_json":"{\"a\":1}"}`))
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d msg = %s", e.Code, e.Message)
	}
	if fake.lastCommit.TemplateID != 0 || fake.lastCommit.UserVersion != "2.1.0" ||
		fake.lastCommit.ExtJSON != `{"a":1}` {
		t.Errorf("input = %+v", fake.lastCommit)
	}
}

// item_list 留空是正常用法：不传就不能凭空造一个空数组塞给微信。
func TestMPSubmitAuditOmitsEmptyItemList(t *testing.T) {
	fake := &fakeMPDev{}
	r := mpRouterWith(t, fake)

	decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/authorizers/"+mpAppID+"/audit",
		`{"version_desc":"首次提审"}`))

	if fake.lastAudit.ItemList != nil {
		t.Errorf("ItemList = %v, want nil", fake.lastAudit.ItemList)
	}
	if fake.lastAudit.VersionDesc != "首次提审" {
		t.Errorf("VersionDesc = %q", fake.lastAudit.VersionDesc)
	}
}

func TestAdminBusinessDomain(t *testing.T) {
	const path = "/api/admin/v1/authorizers/" + mpAppID + "/business-domain"
	const body = `{"action":"delete","domains":["https://sub.example.com"]}`
	var audit domainAudit
	writes := 0
	fake := &fakeMPDev{businessWrite: func(appID, action string, domains []string) error {
		writes++
		if appID != mpAppID || action != "delete" || len(domains) != 1 || domains[0] != "https://sub.example.com" {
			t.Fatal(appID, action, domains)
		}
		return nil
	}}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	mock.ExpectQuery("SELECT tenant_id FROM authorizer").WithArgs(mpAppID).WillReturnRows(sqlmock.NewRows([]string{"tenant_id"}).AddRow(1))
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, mpdev: fake, oplog: &audit, profiles: authorizer.NewRepository(db, nil)})
	if e := decode(t, doAnon(r, "POST", path, body)); e.Code != 401 || writes != 0 {
		t.Fatal(e, writes)
	}
	e := decode(t, doAuthed(r, "GET", path, ""))
	if e.Code != 200 || !strings.Contains(string(e.Data), `"configured":null`) || !strings.Contains(string(e.Data), `"effective":[]`) {
		t.Fatal(e, string(e.Data))
	}
	if e := decode(t, doAuthed(r, "POST", path, body)); e.Code != 200 || writes != 1 || len(audit) != 1 || audit[0].Action != "mp.domain" {
		t.Fatal(e, writes, audit)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if e := decode(t, doAuthed(mpRouterWith(t, fake), "POST", path, `{"action":"delete","domains":["https://sub.example.com"],"effective":[]}`)); e.Code != 400 || writes != 1 {
		t.Fatal(e, writes)
	}
}

func TestMPSetDomainRejectsUnknownAction(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})

	e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/authorizers/"+mpAppID+"/domain",
		`{"action":"wipe"}`))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
}

func TestMPSetPrivacyDistinguishesPreserveAndClear(t *testing.T) {
	for _, tc := range []struct {
		body string
		keep bool
	}{
		{`{"setting_list":null}`, true},
		{`{}`, true},
		{`{"setting_list":[]}`, false},
	} {
		fake := &fakeMPDev{}
		r := mpRouterWith(t, fake)
		e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/authorizers/"+mpAppID+"/privacy", tc.body))
		if e.Code != http.StatusOK || (fake.lastPrivacy == nil) != tc.keep {
			t.Errorf("body %s: code = %d, setting_list = %#v", tc.body, e.Code, fake.lastPrivacy)
		}
	}
}

// 二维码是本组唯一不套信封的成功响应；失败时仍要回信封，
// 否则一次失败在 <img> 里只是一张破图，什么线索都没有。
func TestMPQRCodeReturnsBinaryOnSuccessAndEnvelopeOnFailure(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G'}
	r := mpRouterWith(t, &fakeMPDev{qrcode: png})
	w := doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers/"+mpAppID+"/qrcode", "")
	if w.Body.String() != string(png) {
		t.Errorf("body = %q, want 原始图片二进制", w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("content-type = %q", ct)
	}

	r2 := mpRouterWith(t, &fakeMPDev{qrErr: &wxopen.APIError{ErrCode: 85002, ErrMsg: "no code"}})
	e := decode(t, doAuthed(r2, http.MethodGet, "/api/admin/v1/authorizers/"+mpAppID+"/qrcode", ""))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("失败时 code = %d, want 400 信封", e.Code)
	}
}

// 四类标签语义相反，必须分开成组返回，不能揉进一个列表。
func TestPlatformReconcileSeparatesLabels(t *testing.T) {
	r := newTestRouter(t, testEnv{
		initialized: true, loggedIn: true,
		report: &reconcile.Report{
			Result: reconcile.Result{
				WxOnly:         []string{"wxlost"},
				LocalOnly:      []string{"wxstale"},
				MissingProfile: []string{"wxnoprofile"},
				Both:           2,
			},
			WxTotal: 3, LocalCredentialTotal: 3, LocalProfileTotal: 2,
		},
	})

	body := doAuthed(r, http.MethodPost, "/api/admin/v1/platform/reconcile", "").Body.String()
	for _, want := range []string{
		reconcile.LabelNeedReauth, reconcile.LabelVerify, reconcile.LabelMissingProfile,
		"wxlost", "wxstale", "wxnoprofile",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body 缺 %q: %s", want, body)
		}
	}
}

func TestPlatformDeleteTemplateValidatesID(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})

	e := decode(t, doAuthed(r, http.MethodDelete, "/api/admin/v1/platform/templates/abc", ""))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
}

func TestPlatformTemplateVisibilityRouteRemoved(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})
	got := doAuthed(r, http.MethodPut, "/api/admin/v1/platform/templates/0/visibility", `{"visibility":2,"tenant_ids":["-1"]}`)
	if got.Code != http.StatusNotFound {
		t.Fatalf("legacy route status = %d, want 404", got.Code)
	}
}

func TestPlatformAddTemplateParsesStringDraftID(t *testing.T) {
	const uncalled = -2
	for _, tc := range []struct {
		name      string
		body      string
		code      int
		wantDraft int64
	}{
		{"zero requires project", `{"draft_id":"0","template_type":0,"draft_created_at":1}`, http.StatusBadRequest, uncalled},
		{"positive requires draft time", `{"draft_id":"123","template_type":0,"project_id":"1"}`, http.StatusBadRequest, uncalled},
		{"missing", `{"template_type":0}`, http.StatusBadRequest, uncalled},
		{"negative", `{"draft_id":"-1","template_type":0}`, http.StatusBadRequest, uncalled},
		{"non-integer", `{"draft_id":"1.5","template_type":0}`, http.StatusBadRequest, uncalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeMPDev{lastAddDraft: uncalled}
			r := mpRouterWith(t, fake)
			e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/platform/templates", tc.body))
			if e.Code != tc.code {
				t.Fatalf("code = %d, want %d, msg = %s", e.Code, tc.code, e.Message)
			}
			if fake.lastAddDraft != tc.wantDraft {
				t.Errorf("lastAddDraft = %d, want %d", fake.lastAddDraft, tc.wantDraft)
			}
		})
	}
}

func TestTenantCommitChecksParsedTemplateBeforeUpload(t *testing.T) {
	svc := &fakeMPDev{}
	a := adminapi.New(adminapi.Deps{Registry: &fakeRegistry{initialized: true, mpdev: svc}, Logger: slog.Default()})
	seen := int64(-1)
	h := a.TenantAuthorizers().CommitIfVisible(func(c *gin.Context, id int64) bool {
		seen = id
		if id != 0 {
			httpx.ErrorS(c, httpx.SubNotFound, "模板不存在")
			return false
		}
		return true
	})
	r := gin.New()
	r.POST("/authorizers/:appid/commit", h)
	for _, tc := range []struct {
		template string
		seen     int64
		code     int
		uploaded int64
	}{
		{"bad", -1, 400, -1}, {"7", 7, 404, -1}, {"0", 0, 200, 0},
	} {
		svc.lastCommit.TemplateID = -1
		e := decode(t, doAuthed(r, "POST", "/authorizers/wx/commit", `{"template_id":"`+tc.template+`","user_version":"1"}`))
		if e.Code != tc.code || seen != tc.seen || svc.lastCommit.TemplateID != tc.uploaded {
			t.Fatalf("%+v => %+v seen=%d uploaded=%d", tc, e, seen, svc.lastCommit.TemplateID)
		}
	}
}

func TestAutoReleaseAPI(t *testing.T) {
	fake := &fakeMPDev{}
	r := mpRouterWith(t, fake)
	prefix := "/api/admin/v1/authorizers/" + mpAppID
	e := decode(t, doAuthed(r, "POST", prefix+"/audit", `{"version_id":"21","auto_release":true}`))
	if e.Code != 200 || !fake.lastAudit.AutoRelease || fake.lastAudit.VersionID != 21 {
		t.Fatal(e, fake.lastAudit)
	}
	url := prefix + "/versions/9007199254740993/auto-release"
	for _, body := range []string{`{"audit_id":"12"}`, `{"audit_id":"0","auto_release":true}`, `{"auto_release":false}`} {
		if e := decode(t, doAuthed(r, "PUT", url, body)); e.Code != 400 {
			t.Fatal(body, e)
		}
	}
	w := doAuthed(r, "PUT", url, `{"audit_id":"9007199254740995","auto_release":false}`)
	for _, s := range []string{`"auto_release":false`, `"id":"9007199254740993"`, `"audit_id":"9007199254740995"`, `"auto_release_status":"none"`, `"auto_release_error":""`} {
		if !strings.Contains(w.Body.String(), s) {
			t.Fatal(w.Body.String())
		}
	}
}

func TestMPCategoryValidation(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})
	for _, tt := range []struct {
		action, body string
		code         int
	}{
		{"add", `{"first":1,"second":2}`, 200},
		{"delete", `{"first":1}`, 400},
		{"modify", `{"first":1,"second":2}`, 400},
		{"modify", `{"first":1,"second":2,"certificates":[{"key":"证件","value":"temp"}]}`, 200},
		{"add", `{"first":1,"second":2,"certificates":[{"key":"证件","value":""}]}`, 400},
	} {
		e := decode(t, doAuthed(r, "POST", "/api/admin/v1/authorizers/"+mpAppID+"/categories/"+tt.action, tt.body))
		if e.Code != tt.code {
			t.Errorf("%s %s: %+v", tt.action, tt.body, e)
		}
	}
}

func TestMPAuditCategoryLimit(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})
	e := decode(t, doAuthed(r, "POST", "/api/admin/v1/authorizers/"+mpAppID+"/audit", `{"item_list":[{},{},{},{},{},{}]}`))
	if e.Code != 400 {
		t.Fatalf("超过 5 个提审类目: %+v", e)
	}
}

func TestMPCategoryFiles(t *testing.T) {
	for _, tc := range []struct {
		payload string
		code    int
	}{
		{"\x89PNG\r\n\x1a\n" + strings.Repeat("a", 2<<20-8), 200},
		{"\x89PNG\r\n\x1a\n" + strings.Repeat("a", 2<<20), 400},
		{"<html>bad</html>", 400},
	} {
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		part, err := form.CreateFormFile("file", "license.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(tc.payload)); err != nil {
			t.Fatal(err)
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/api/admin/v1/authorizers/"+mpAppID+"/categories/file", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.AddCookie(&http.Cookie{Name: adminsession.CookieAdmin, Value: testAdminSessionID})
		w := httptest.NewRecorder()
		mpRouterWith(t, &fakeMPDev{}).ServeHTTP(w, req)
		e := decode(t, w)
		if e.Code != tc.code {
			t.Fatalf("code=%d want %d", e.Code, tc.code)
		}
	}
}

func TestWorkspacePrivacyWrites(t *testing.T) {
	fake := &fakeMPDev{}
	a := adminapi.New(adminapi.Deps{Registry: &fakeRegistry{initialized: true, mpdev: fake}, Logger: slog.Default()})
	allowed := true
	h := a.TenantAuthorizers().WithWriteChecks(func(c *gin.Context) bool {
		if !allowed {
			httpx.ErrorL(c, 403, "账号已移出工作空间")
		}
		return allowed
	}, nil)
	r := gin.New()
	for _, route := range h.Routes("member", nil) {
		if route.Method == "POST" && strings.HasPrefix(route.Path, "/privacy") {
			r.POST("/:appid"+route.Path, route.Handler)
		}
	}
	for _, tc := range []struct {
		header string
		owns   bool
		want   int
	}{{"", true, 400}, {"1", false, 403}, {"1", true, 200}} {
		allowed = tc.owns
		for _, path := range []string{"/privacy", "/privacy/file"} {
			var body bytes.Buffer
			contentType := "application/json"
			if path == "/privacy" {
				body.WriteString(`{"owner_setting":{"contact_qq":"123","notice_method":"公告"},"setting_list":[]}`)
			} else {
				form := multipart.NewWriter(&body)
				part, err := form.CreateFormFile("file", "extra.txt")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := part.Write(make([]byte, 100*1024)); err != nil {
					t.Fatal(err)
				}
				if err := form.Close(); err != nil {
					t.Fatal(err)
				}
				contentType = form.FormDataContentType()
			}
			req := httptest.NewRequest("POST", "/"+mpAppID+path, &body)
			req.Header.Set("X-Workspace-Request", tc.header)
			req.Header.Set("Content-Type", contentType)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if e := decode(t, w); e.Code != tc.want {
				t.Fatalf("%s %+v got %+v", path, tc, e)
			}
		}
		if (fake.lastPrivacy != nil) != (tc.want == 200) {
			t.Fatalf("unexpected write: %+v", tc)
		}
	}
}
