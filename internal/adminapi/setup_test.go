package adminapi_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

// envelope 解标准信封。成功用 code/data，失败用 code/message。
type envelope struct {
	Code    int             `json:"code"`
	SubCode int             `json:"subCode"`
	Data    json.RawMessage `json:"data"`
	Message string          `json:"message"`
}

func decode(t *testing.T, w *httptest.ResponseRecorder) envelope {
	t.Helper()
	var e envelope
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("解信封失败: %v, body = %s", err, w.Body.String())
	}
	return e
}

// do 发一个 JSON 请求。
func do(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// doWithCookie 发一个 JSON 请求并附带指定 Cookie —— 用于串起
// unlock 签发会话、complete 消费会话这类跨请求流程。
func doWithCookie(r *gin.Engine, method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// findCookie 从响应里取出指定名字的 Cookie；未下发直接 Fatal，
// 调用方无需在每个测试里重复判空。
func findCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("响应未下发 %s Cookie", name)
	return nil
}

// HTTP 状态恒 200，真实码进信封 —— 这是本项目 /api 的硬约定。
func TestSetupStatusUsesEnvelope(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: false})

	w := do(r, http.MethodGet, "/api/admin/v1/setup/status", "")
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200（真实码必须进信封）", w.Code)
	}
	e := decode(t, w)
	if e.Code != http.StatusOK {
		t.Fatalf("信封 code = %d, want 200", e.Code)
	}
	var data struct {
		Initialized bool `json:"initialized"`
	}
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatalf("解 data 失败: %v", err)
	}
	if data.Initialized {
		t.Error("initialized = true, want false")
	}
}

func TestSetupUnlockRejectsBadToken(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: false, setupToken: "goodtoken"})

	e := decode(t, do(r, http.MethodPost, "/api/admin/v1/setup/unlock", `{"token":"badtoken"}`))
	if e.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401", e.Code)
	}
}

// 已初始化后 unlock / complete 必须整体消失。
//
// [重要] /setup/status 刻意不在此列：前端靠它决定「跳 /setup 还是跳登录页」，
// 已初始化时它必须仍然回 200 并如实回报 initialized=true。回 404 会让前端无从判断。
func TestSetupEndpointsGoneAfterInit(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true})

	for _, path := range []string{"/api/admin/v1/setup/unlock", "/api/admin/v1/setup/complete"} {
		e := decode(t, do(r, http.MethodPost, path, `{}`))
		if e.Code != http.StatusNotFound {
			t.Errorf("%s: code = %d, want 404", path, e.Code)
		}
	}
}

func TestSetupStatusStaysAvailableAfterInit(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true})

	e := decode(t, do(r, http.MethodGet, "/api/admin/v1/setup/status", ""))
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}
	if !strings.Contains(string(e.Data), `"initialized":true`) {
		t.Errorf("data = %s, want initialized=true", e.Data)
	}
}

// 未持 setup 会话就调 complete 必须 401，不能靠「反正 token 对了」放行。
func TestSetupCompleteRequiresUnlockedSession(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: false, setupToken: "goodtoken"})

	body := `{"username":"admin","password":"correct-horse-battery",
		"component_appid":"wx1234567890abcdef","app_secret":"s","token":"t",
		"encoding_aes_key":"abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"}`
	e := decode(t, do(r, http.MethodPost, "/api/admin/v1/setup/complete", body))
	if e.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d, want 401", e.Code)
	}
}

// TestSetupUnlockThenCompleteSucceeds 是唯一一条串起 unlock → complete
// 完整成功路径的测试。它是本任务的核心：若 setup.go 里签发 Cookie 那行
// 误把 adminsession.CookieSetup 传成了 CookieAdmin，本测试必须 FAIL——
// findCookie 会在 unlock 响应里找不到名为 CookieSetup 的 Cookie。
func TestSetupUnlockThenCompleteSucceeds(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: false, setupToken: "goodtoken"})

	unlockResp := do(r, http.MethodPost, "/api/admin/v1/setup/unlock", `{"token":"goodtoken"}`)
	if e := decode(t, unlockResp); e.Code != http.StatusOK {
		t.Fatalf("unlock code = %d, want 200", e.Code)
	}
	// 断言名字恰好是 adminsession.CookieSetup —— 不是随便哪个 Cookie。
	setupCookie := findCookie(t, unlockResp, adminsession.CookieSetup)

	body := `{"username":"admin","password":"correct-horse-battery",
		"component_appid":"wx1234567890abcdef","app_secret":"s","token":"t",
		"encoding_aes_key":"abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"}`
	completeResp := doWithCookie(r, http.MethodPost, "/api/admin/v1/setup/complete", body, setupCookie)
	if e := decode(t, completeResp); e.Code != http.StatusOK {
		t.Fatalf("complete code = %d, want 200", e.Code)
	}

	// complete 成功后 setup 会话必须被清掉，不能留着让人拿旧 Cookie 重放。
	cleared := findCookie(t, completeResp, adminsession.CookieSetup)
	if cleared.MaxAge >= 0 || cleared.Value != "" {
		t.Errorf("complete 后 %s 未被清除: MaxAge=%d value=%q",
			adminsession.CookieSetup, cleared.MaxAge, cleared.Value)
	}
}

func TestSetupRejectsCallbackPath(t *testing.T) {
	r := newTestRouter(t, testEnv{setupToken: "goodtoken"})
	unlock := do(r, http.MethodPost, "/api/admin/v1/setup/unlock", `{"token":"goodtoken"}`)
	cookie := findCookie(t, unlock, adminsession.CookieSetup)
	body := `{"username":"admin","password":"correct-horse-battery",
		"component_appid":"wx1234567890abcdef","app_secret":"s","token":"t",
		"encoding_aes_key":"abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG",
		"wechat_callback_origin":"https://wx.example.com/wx/isv/callback"}`
	e := decode(t, doWithCookie(r, http.MethodPost, "/api/admin/v1/setup/complete", body, cookie))
	if e.Code != http.StatusBadRequest || !strings.Contains(e.Message, "微信回调") {
		t.Fatalf("invalid callback origin: %+v", e)
	}
}

func TestSetupRecoveryRequiresOwner(t *testing.T) {
	r := newTestRouter(t, testEnv{setupToken: "goodtoken", setupCompleteErr: fmt.Errorf("restore: %w", adminuser.ErrOwnerRequired)})
	unlock := do(r, http.MethodPost, "/api/admin/v1/setup/unlock", `{"token":"goodtoken"}`)
	cookie := findCookie(t, unlock, adminsession.CookieSetup)
	body := `{"username":"sub-admin","password":"correct-horse-battery",
		"component_appid":"wx1234567890abcdef","app_secret":"s","token":"t",
		"encoding_aes_key":"abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"}`
	e := decode(t, doWithCookie(r, http.MethodPost, "/api/admin/v1/setup/complete", body, cookie))
	if e.Code != 400 || e.Message != "请使用现任所有者账号恢复服务商配置" {
		t.Fatalf("recovery response code=%d message=%q", e.Code, e.Message)
	}
}

// TestSetupCompleteRejectsShortPassword 锁住 ErrPasswordTooShort → 400 的分流，
// 防止它被 default 分支误吞成 500。
func TestSetupCompleteRejectsShortPassword(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: false, setupToken: "goodtoken"})

	unlockResp := do(r, http.MethodPost, "/api/admin/v1/setup/unlock", `{"token":"goodtoken"}`)
	setupCookie := findCookie(t, unlockResp, adminsession.CookieSetup)

	body := `{"username":"admin","password":"short",
		"component_appid":"wx1234567890abcdef","app_secret":"s","token":"t",
		"encoding_aes_key":"abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"}`
	e := decode(t, doWithCookie(r, http.MethodPost, "/api/admin/v1/setup/complete", body, setupCookie))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
}

// TestSetupCompleteRejectsLongPassword 锁住 ErrPasswordTooLong → 400 的分流。
//
// bcrypt 对 >72 字节的输入直接失败。修复前这条错误落进 default 分支，回的是
// 500「初始化失败，请检查服务商凭据是否正确」—— 密码超长却被指去查服务商凭据。
// 所以这里不只断言 400，还断言文案真的指向密码。
func TestSetupCompleteRejectsLongPassword(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: false, setupToken: "goodtoken"})

	unlockResp := do(r, http.MethodPost, "/api/admin/v1/setup/unlock", `{"token":"goodtoken"}`)
	setupCookie := findCookie(t, unlockResp, adminsession.CookieSetup)

	// 73 字节：恰好越过 bcrypt 的 72 字节上限。
	long := strings.Repeat("a", adminuser.MaxPasswordLen+1)
	body := `{"username":"admin","password":"` + long + `",
		"component_appid":"wx1234567890abcdef","app_secret":"s","token":"t",
		"encoding_aes_key":"abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"}`
	e := decode(t, doWithCookie(r, http.MethodPost, "/api/admin/v1/setup/complete", body, setupCookie))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
	if !strings.Contains(e.Message, "密码") {
		t.Errorf("message = %q —— 文案没有指向密码，使用者会去查服务商凭据", e.Message)
	}
}

// 登录失败必须只有一种响应：区分「用户不存在」与「密码错」等于送一个用户名枚举接口。
func TestLoginFailuresAreIndistinguishable(t *testing.T) {
	r := newTestRouter(t, testEnv{
		initialized:  true,
		adminUser:    "admin",
		adminPasswrd: "correct-horse-battery",
	})

	noSuchUser := decode(t, do(r, http.MethodPost, "/api/admin/v1/auth/login",
		`{"username":"nobody","password":"correct-horse-battery"}`))
	wrongPass := decode(t, do(r, http.MethodPost, "/api/admin/v1/auth/login",
		`{"username":"admin","password":"wrong-horse-battery"}`))

	if noSuchUser.Code != http.StatusUnauthorized || wrongPass.Code != http.StatusUnauthorized {
		t.Fatalf("code = %d / %d, want 401 / 401", noSuchUser.Code, wrongPass.Code)
	}
	if noSuchUser.Message != wrongPass.Message {
		t.Errorf("两种失败的 message 不同：%q vs %q —— 泄露了用户名是否存在",
			noSuchUser.Message, wrongPass.Message)
	}
}

// 登录成功必须下发 HttpOnly + Secure + SameSite=Strict 的 Cookie。
func TestLoginSetsHardenedCookie(t *testing.T) {
	r := newTestRouter(t, testEnv{
		initialized:  true,
		adminUser:    "admin",
		adminPasswrd: "correct-horse-battery",
	})

	w := do(r, http.MethodPost, "/api/admin/v1/auth/login",
		`{"username":"admin","password":"correct-horse-battery"}`)
	if e := decode(t, w); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", e.Code)
	}

	cookies := w.Result().Cookies()
	var got *http.Cookie
	for _, c := range cookies {
		if c.Name == "wxcp_admin_session" {
			got = c
		}
	}
	if got == nil {
		t.Fatal("未下发 wxcp_admin_session Cookie")
	}
	if !got.HttpOnly {
		t.Error("Cookie 缺 HttpOnly")
	}
	if !got.Secure {
		t.Error("Cookie 缺 Secure")
	}
	if got.SameSite != http.SameSiteStrictMode {
		t.Errorf("SameSite = %v, want Strict", got.SameSite)
	}
}

// 未登录访问受保护端点必须 401（**已初始化**时）。
func TestProtectedEndpointRequiresSession(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true})

	for _, path := range []string{"/api/admin/v1/auth/me", "/api/admin/v1/authorizers"} {
		e := decode(t, do(r, http.MethodGet, path, ""))
		if e.Code != http.StatusUnauthorized {
			t.Errorf("%s: code = %d, want 401", path, e.Code)
		}
	}
}

// 未初始化时 /api/admin/v1 的其余端点必须 403，不是 401 —— 设计文档 §5.1。
//
// [重要] 这不是「哪个码都行」的口味问题：前端 lib/api 靠 401 跳登录页、
// 403 跳 setup 向导两分（设计 §11）。未初始化时库里没有管理员账号，回 401
// 会把人送去一个永远登不进去的登录页，而真正该去的初始化向导没有任何信号指向它。
// 就绪门因此必须排在会话门**前面**，否则会话门先判 401，403 永远轮不到。
func TestUninitializedProtectedEndpointsReturn403(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: false})

	for _, path := range []string{"/api/admin/v1/authorizers", "/api/admin/v1/auth/me"} {
		e := decode(t, do(r, http.MethodGet, path, ""))
		if e.Code == http.StatusUnauthorized {
			t.Errorf("%s: code = 401 —— 未初始化被说成了未登录，前端会跳登录页而不是 setup", path)
			continue
		}
		if e.Code != http.StatusForbidden {
			t.Errorf("%s: code = %d, want 403", path, e.Code)
		}
	}
}

// 未初始化时 setup 组与 auth/login 不受就绪门影响：
// 前者正是那个状态下唯一该活着的入口，后者维持既有的 401 行为。
func TestUninitializedSetupAndLoginNotGated(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: false, setupToken: "goodtoken"})

	if e := decode(t, do(r, http.MethodGet, "/api/admin/v1/setup/status", "")); e.Code != http.StatusOK {
		t.Errorf("setup/status code = %d, want 200", e.Code)
	}
	if e := decode(t, do(r, http.MethodPost, "/api/admin/v1/setup/unlock",
		`{"token":"goodtoken"}`)); e.Code != http.StatusOK {
		t.Errorf("setup/unlock code = %d, want 200", e.Code)
	}
	e := decode(t, do(r, http.MethodPost, "/api/admin/v1/auth/login",
		`{"username":"admin","password":"correct-horse-battery"}`))
	if e.Code != http.StatusUnauthorized {
		t.Errorf("auth/login code = %d, want 401（登录不挂就绪门）", e.Code)
	}
}

// 就绪检查本身失败（读库失败、主密钥解不开密文）不是「未初始化」：
// 必须 500 并走 httpx.Fail 记下真实 err，而不是 403 把人指去重走 setup ——
// 那正好会覆盖掉本来好好的配置。
func TestAdminReadyGateMapsServerFaultTo500(t *testing.T) {
	r := newTestRouter(t, testEnv{
		initialized: false,
		loggedIn:    true,
		readyErr:    errors.New("systemconfig: 读库失败"),
	})

	e := decode(t, doAuthed(r, http.MethodGet, "/api/admin/v1/authorizers", ""))
	if e.Code != http.StatusInternalServerError {
		t.Fatalf("code = %d, want 500", e.Code)
	}
}

// doWithIP 发一个 JSON 请求并指定来源 IP（写进 RemoteAddr）。
// gin 的 ClientIP() 在无可信代理头时直接取 RemoteAddr，这是驱动登录失败
// 限速按 (用户名, IP) 计数的唯一途径。
func doWithIP(r *gin.Engine, method, path, body, ip string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":12345"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// 登录失败限速：同一 (用户名, IP) 5 分钟内最多 10 次失败，第 11 次必须
// 429 而非 401 —— 设计文档 §5.3。换一个 IP 或用户名不受影响。
func TestLoginFailRateLimit(t *testing.T) {
	r := newTestRouter(t, testEnv{
		initialized:  true,
		adminUser:    "admin",
		adminPasswrd: "correct-horse-battery",
	})

	const ip = "203.0.113.10"
	// 10 次对应 auth.go 里的 loginFailMax（设计文档 §5.3）。测试在外部
	// _test 包，拿不到该未导出常量，故按契约硬编码——如实现改了阈值，
	// 这条测试也该跟着改，不算耦合过紧。
	const maxFails = 10
	failBody := `{"username":"admin","password":"wrong-horse-battery"}`

	for i := 1; i <= maxFails; i++ {
		e := decode(t, doWithIP(r, http.MethodPost, "/api/admin/v1/auth/login", failBody, ip))
		if e.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次失败: code = %d, want 401", i, e.Code)
		}
	}

	e := decode(t, doWithIP(r, http.MethodPost, "/api/admin/v1/auth/login", failBody, ip))
	if e.Code != http.StatusTooManyRequests {
		t.Fatalf("第 %d 次失败: code = %d, want 429（应触发限速）", maxFails+1, e.Code)
	}

	// 换一个 IP：同一用户名不受限速影响。
	other := decode(t, doWithIP(r, http.MethodPost, "/api/admin/v1/auth/login", failBody, "203.0.113.20"))
	if other.Code != http.StatusUnauthorized {
		t.Errorf("换 IP 后 code = %d, want 401（不该被限速拦下）", other.Code)
	}

	// 换一个用户名：同一 IP 不受限速影响。
	otherUserBody := `{"username":"nobody-else","password":"wrong-horse-battery"}`
	otherUser := decode(t, doWithIP(r, http.MethodPost, "/api/admin/v1/auth/login", otherUserBody, ip))
	if otherUser.Code != http.StatusUnauthorized {
		t.Errorf("换用户名后 code = %d, want 401（不该被限速拦下）", otherUser.Code)
	}
}
