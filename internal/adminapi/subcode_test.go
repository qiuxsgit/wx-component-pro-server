package adminapi_test

import (
	"fmt"
	"net/http"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// 现有接口换成具体子码后，code 必须与原来一致（subCode/100），这里一并断言。
func assertSub(t *testing.T, e envelope, want int) {
	t.Helper()
	if e.SubCode != want {
		t.Fatalf("subCode = %d, want %d（code = %d, message = %s）", e.SubCode, want, e.Code, e.Message)
	}
	if e.Code != want/100 {
		t.Fatalf("code = %d, want %d", e.Code, want/100)
	}
}

func TestAdminSubCodes(t *testing.T) {
	mpPath := func(p string) string { return "/api/admin/v1/authorizers/" + mpAppID + p }

	t.Run("未登录 40101", func(t *testing.T) {
		r := newTestRouter(t, testEnv{initialized: true})
		assertSub(t, decode(t, doAnon(r, http.MethodGet, "/api/admin/v1/auth/me", "")), httpx.SubNotLoggedIn)
	})
	t.Run("密码错误 40102", func(t *testing.T) {
		r := newTestRouter(t, testEnv{initialized: true, adminUser: "admin", adminPasswrd: "correct-horse-battery"})
		e := decode(t, do(r, http.MethodPost, "/api/admin/v1/auth/login",
			`{"username":"admin","password":"wrong-horse-battery"}`))
		assertSub(t, e, httpx.SubBadCredentials)
	})
	t.Run("登录限频 42901", func(t *testing.T) {
		r := newTestRouter(t, testEnv{initialized: true, adminUser: "admin", adminPasswrd: "correct-horse-battery"})
		body := `{"username":"admin","password":"wrong-horse-battery"}`
		for i := 0; i < 10; i++ {
			doWithIP(r, http.MethodPost, "/api/admin/v1/auth/login", body, "203.0.113.30")
		}
		e := decode(t, doWithIP(r, http.MethodPost, "/api/admin/v1/auth/login", body, "203.0.113.30"))
		assertSub(t, e, httpx.SubTooManyRequests)
	})
	t.Run("缺参数仍是通用码 40000", func(t *testing.T) {
		r := newTestRouter(t, testEnv{initialized: true})
		assertSub(t, decode(t, do(r, http.MethodPost, "/api/admin/v1/auth/login", `{}`)), 40000)
	})
	t.Run("未初始化 40304", func(t *testing.T) {
		r := newTestRouter(t, testEnv{initialized: false, loggedIn: true})
		assertSub(t, decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers", "")), httpx.SubNotInitialized)
	})
	t.Run("不是小程序 40006", func(t *testing.T) {
		r := mpRouterWith(t, &fakeMPDev{commitErr: mpdev.ErrNotMiniProgram})
		e := decode(t, doAuthed(r, http.MethodPost, mpPath("/commit"), `{"template_id":"7","user_version":"1.0"}`))
		assertSub(t, e, httpx.SubNotMiniProgram)
	})
	t.Run("微信拒绝 40005", func(t *testing.T) {
		r := mpRouterWith(t, &fakeMPDev{auditErr: &wxopen.APIError{ErrCode: 85085, ErrMsg: "audit limit reached"}})
		assertSub(t, decode(t, doAuthed(r, http.MethodPost, mpPath("/audit"), `{}`)), httpx.SubWechatAPIError)
	})

	mpConflicts := []struct {
		name   string
		fake   *fakeMPDev
		method string
		path   string
		body   string
		want   int
	}{
		{"没有体验版", &fakeMPDev{auditErr: mpdev.ErrNoTrialVersion}, http.MethodPost, "/audit", `{}`, httpx.SubNoTrialVersion},
		{"审核进行中", &fakeMPDev{auditErr: mpdev.ErrAuditInProgress}, http.MethodPost, "/audit", `{}`, httpx.SubAuditInProgress},
		{"没有审核可撤回", &fakeMPDev{withdrawErr: mpdev.ErrNoAuditing}, http.MethodDelete, "/audit", "", httpx.SubNoAuditing},
		{"没有待发布版本", &fakeMPDev{releaseErr: mpdev.ErrNoApprovedVersion}, http.MethodPost, "/release", `{"version_id":"1","audit_id":"2"}`, httpx.SubNoApprovedVersion},
	}
	for _, tc := range mpConflicts {
		t.Run(tc.name, func(t *testing.T) {
			r := mpRouterWith(t, tc.fake)
			assertSub(t, decode(t, doAuthed(r, tc.method, mpPath(tc.path), tc.body)), tc.want)
		})
	}

	tokenCases := []struct {
		name string
		path string
		err  error
		want int
	}{
		{"ticket 未就绪", componentTokenRefreshPath, fmt.Errorf("包一层: %w", component.ErrTicketNotReady), httpx.SubTicketNotReady},
		{"需重新授权", authorizerTokenRefreshPath, fmt.Errorf("包一层: %w", authorizer.ErrNeedReauth), httpx.SubNeedReauth},
		{"微信拒绝", componentTokenRefreshPath, &wxopen.APIError{ErrCode: 40125, ErrMsg: "invalid appsecret"}, httpx.SubWechatAPIError},
	}
	for _, tc := range tokenCases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tokens: &fakeTokens{err: tc.err}})
			assertSub(t, decode(t, doAuthed(r, http.MethodPost, tc.path, "")), tc.want)
		})
	}

	t.Run("流水无密文 40915", func(t *testing.T) {
		r := newTestRouter(t, testEnv{initialized: true, loggedIn: true,
			callbackEvents: []*callback.Event{{ID: 4101, InfoType: "component_verify_ticket"}}})
		e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/platform/callback-events/4101/replay", ""))
		assertSub(t, e, httpx.SubReplayUnavailable)
	})
	t.Run("流水不存在仍是通用码 40400", func(t *testing.T) {
		r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
		e := decode(t, doAuthed(r, http.MethodPost, "/api/admin/v1/platform/callback-events/999/replay", ""))
		assertSub(t, e, 40400)
	})
}

func TestAdminWriteWithoutAuditWriter(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, adminRole: adminuser.RoleOwner})
	e := decode(t, doAuthed(r, "PATCH", "/api/admin/v1/admin-users/invalid", `{"status":0}`))
	if e.Code != 400 {
		t.Fatalf("code = %d, want 400", e.Code)
	}
}

func TestChildAdminRetainsPlatformAccess(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
	e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers", ""))
	if e.Code != 200 {
		t.Fatalf("platform route code = %d, want 200", e.Code)
	}
	assertSub(t, decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/admin-users", "")), httpx.SubForbidden)
}
