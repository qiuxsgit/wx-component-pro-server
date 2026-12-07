package adminapi_test

import (
	"bytes"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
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
			&fakeMPDev{releaseErr: mpdev.ErrNoApprovedVersion}, http.MethodPost, "/release", `{}`,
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

func TestPlatformAuthURLValidatesParams(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})

	for _, q := range []string{
		"", // 缺 redirect_uri
		"?redirect_uri=https://a.com&auth_type=9", // auth_type 越界
		"?redirect_uri=https://a.com&tenant_id=abc",
		"?redirect_uri=https://a.com&tenant_id=",
		"?redirect_uri=https://a.com&kind=PC", // kind 只认小写
	} {
		e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/platform/auth-url"+q, ""))
		if e.Code != http.StatusBadRequest {
			t.Errorf("q=%q code = %d, want 400", q, e.Code)
		}
	}
}

// [重要] 授权链接里带着 pre_auth_code，但响应体不该单独回传它，
// 更不该回传任何令牌。
func TestPlatformAuthURLReturnsOnlyURL(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})

	w := doAuthed(r, http.MethodGet,
		"/api/admin/v1/platform/auth-url?redirect_uri=https%3A%2F%2Fa.com%2Fcb&auth_type=2&kind=mobile", "")
	body := w.Body.String()

	if !strings.Contains(body, "bindcomponent") || !strings.Contains(body, "wechat_redirect") {
		t.Fatalf("body = %s，移动端链接形态不对", body)
	}
	if !strings.Contains(body, "state%3D") {
		t.Errorf("授权回跳缺少一次性 state: %s", body)
	}
	if strings.Contains(body, `"pre_auth_code"`) {
		t.Error("响应体单独回传了 pre_auth_code")
	}
}

func TestPlatformAuthURLKeepsRawRedirect(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
	const raw = "https://admin.example/landing?z=%2f%41&return=a;b&%73tate=stale&a=one%20two&state=again#%66inish"
	e := decode(t, doAuthed(r, "GET", "/api/admin/v1/platform/auth-url?redirect_uri="+url.QueryEscape(raw), ""))
	if e.Code != 200 {
		t.Fatalf("auth url: %d %s", e.Code, e.Message)
	}
	data := decodeMap(t, e.Data)
	assertExactKeys(t, "auth-url", data, []string{"kind", "url", "auth_type"})
	link, err := url.Parse(data["url"].(string))
	if err != nil {
		t.Fatal(err)
	}
	got := link.Query().Get("redirect_uri")
	// Only state may change. The spelling and order of other fields and fragment are opaque.
	state := regexp.MustCompile(`[?&]state=[A-Za-z0-9_-]{43}`)
	if len(state.FindAllStringIndex(got, -1)) != 1 || state.ReplaceAllString(got, "") != "https://admin.example/landing?z=%2f%41&return=a;b&a=one%20two#%66inish" {
		t.Fatalf("changed redirect: %s", got)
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

func TestPlatformDeleteTemplatePassesZeroID(t *testing.T) {
	fake := &fakeMPDev{lastDeleteID: -1, deleteErr: &wxopen.APIError{ErrCode: 85064}}
	r := mpRouterWith(t, fake)
	e := decode(t, doAuthed(r, http.MethodDelete, "/api/admin/v1/platform/templates/0", ""))
	assertSub(t, e, httpx.SubWechatAPIError)
	if fake.lastDeleteID != 0 {
		t.Fatalf("lastDeleteID = %d, want 0", fake.lastDeleteID)
	}
}

func TestPlatformTemplateVisibilityParsesZeroID(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})
	e := decode(t, doAuthed(r, http.MethodPut, "/api/admin/v1/platform/templates/0/visibility",
		`{"visibility":2,"tenant_ids":["-1"]}`))
	if e.Code != http.StatusBadRequest || !strings.Contains(e.Message, "tenant_id") {
		t.Fatalf("expected tenant_id validation, got code = %d, msg = %s", e.Code, e.Message)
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
		{"zero", `{"draft_id":"0","template_type":0}`, http.StatusOK, 0},
		{"positive", `{"draft_id":"123","template_type":0}`, http.StatusOK, 123},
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
