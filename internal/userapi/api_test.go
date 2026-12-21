package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/captcha"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

const phone = "13800000000"

type fixture struct {
	router       *gin.Engine
	cache        *cache.Local
	accounts     *fakeAccounts
	codes        *fakeSMS
	tenants      *fakeTenants
	settings     *platformsetting.Settings
	sessionCache *failingIndexCache
	logs         *memoryLog
}

func newFixture(t *testing.T, publicOrigins ...string) fixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	f := fixture{router: gin.New(), cache: cache.NewLocal(), accounts: &fakeAccounts{},
		logs: &memoryLog{}, codes: &fakeSMS{}, tenants: &fakeTenants{}, settings: &platformsetting.Settings{TenantQuotaDefault: 1}}
	f.sessionCache = &failingIndexCache{Cache: f.cache}
	if err := f.router.SetTrustedProxies(nil); err != nil {
		t.Fatal(err)
	}
	New(Deps{PublicOrigins: func(context.Context) ([]string, error) { return publicOrigins, nil }, Oplog: f.logs, Accounts: f.accounts, Tenants: f.tenants, Settings: fakeSettings{f.settings}, Cache: f.cache,
		Captcha: fakeCaptcha{}, SMS: f.codes, Sessions: usersession.NewStore(f.sessionCache)}).Register(f.router.Group("/api/v1"))
	return f
}

type response struct {
	Code    int             `json:"code"`
	SubCode int             `json:"subCode"`
	Data    json.RawMessage `json:"data"`
}

func (f fixture) request(t *testing.T, method, path, body string, cookie *http.Cookie) (response, []*http.Cookie) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("%s %s status=%d body=%s", method, path, w.Code, w.Body.String())
	}
	var envelope response
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope, w.Result().Cookies()
}

func (f fixture) loginSMS(t *testing.T) *http.Cookie {
	t.Helper()
	res, cookies := f.request(t, http.MethodPost, "/auth/login/sms", `{"phone":"13800000000","code":"123456"}`, nil)
	if res.Code != 200 || len(cookies) != 1 || cookies[0].Name != usersession.CookieName {
		t.Fatalf("SMS login = %+v, %v", res, cookies)
	}
	return cookies[0]
}

func TestCaptchaAndSMSRequests(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 30; i++ {
		res, _ := f.request(t, http.MethodGet, "/auth/captcha", "", nil)
		if res.Code != 200 || !strings.Contains(string(res.Data), `"captcha_id":"challenge"`) {
			t.Fatalf("captcha = %+v", res)
		}
	}
	res, _ := f.request(t, http.MethodGet, "/auth/captcha", "", nil)
	if res.SubCode != httpx.SubTooManyRequests {
		t.Fatalf("captcha rate limit = %+v", res)
	}
	res, _ = f.request(t, http.MethodPost, "/auth/sms-code", `{"phone":"13800000000","scene":"login","captcha_value":"bad"}`, nil)
	if res.SubCode != httpx.SubCaptchaInvalid || f.codes.sent != "" {
		t.Fatalf("bad captcha = %+v, sent=%q", res, f.codes.sent)
	}
	res, _ = f.request(t, http.MethodPost, "/auth/sms-code", `{"phone":"13800000000","scene":"reset_password","captcha_value":"ABCD"}`, nil)
	if res.Code != 200 || f.codes.sent != "" {
		t.Fatalf("unknown reset = %+v, sent=%q", res, f.codes.sent)
	}
	res, _ = f.request(t, http.MethodPost, "/auth/sms-code", `{"phone":"13800000000","scene":"login","captcha_value":"ABCD"}`, nil)
	if res.Code != 200 || f.codes.sent != sms.SceneLogin {
		t.Fatalf("login send = %+v, sent=%q", res, f.codes.sent)
	}
	f.codes.sendErr = sms.ErrDailyQuota
	res, _ = f.request(t, http.MethodPost, "/auth/sms-code", `{"phone":"13800000000","scene":"login","captcha_value":"ABCD"}`, nil)
	if res.SubCode != httpx.SubSMSDailyQuotaExhausted {
		t.Fatalf("daily quota = %+v", res)
	}
}

func TestRegisterWithSMSAndPassword(t *testing.T) {
	f := newFixture(t)
	for _, invalid := range []string{
		`{"phone":"13800000000","code":"123456","password":""}`,
		`{"phone":"13800000000","code":"123456","password":"abc"}`,
		`{"phone":"13800000000","code":"123456","password":"sample123","nickname":"` + strings.Repeat("长", 41) + `"}`,
	} {
		got, cookies := f.request(t, http.MethodPost, "/auth/register", invalid, nil)
		if got.Code != 400 || len(cookies) != 0 || f.accounts.row != nil || f.codes.verified != "" {
			t.Fatalf("invalid registration = %+v, cookies=%d", got, len(cookies))
		}
	}
	got, cookies := f.request(t, http.MethodPost, "/auth/register", `{"phone":"13800000000","code":"invalid","password":"sample123"}`, nil)
	if got.SubCode != httpx.SubSMSCodeInvalid || len(cookies) != 0 || f.accounts.row != nil {
		t.Fatalf("unverified registration = %+v, cookies=%d", got, len(cookies))
	}
	got, cookies = f.request(t, http.MethodPost, "/auth/register",
		`{"phone":"13800000000","code":"123456","nickname":" 李小满 ","password":"sample123"}`, nil)
	if got.Code != 200 || len(cookies) != 1 || cookies[0].Name != usersession.CookieName ||
		f.codes.verified != "register" || string(got.Data) != `{"account_id":"9007199254740993","phone":"13800000000","has_password":true,"nickname":"李小满"}` {
		t.Fatalf("registration = %+v, cookies=%d, scene=%q", got, len(cookies), f.codes.verified)
	}
	got, cookies = f.request(t, http.MethodPost, "/auth/register",
		`{"phone":"13800000000","code":"123456","nickname":"另一个昵称","password":"different123"}`, nil)
	if got.SubCode != httpx.SubPhoneAlreadyRegistered || len(cookies) != 0 || f.accounts.row.Nickname != "李小满" {
		t.Fatalf("duplicate registration = %+v, cookies=%d", got, len(cookies))
	}
	got, _ = f.request(t, http.MethodPost, "/auth/login/password", `{"phone":"13800000000","password":"sample123"}`, nil)
	if got.Code != 200 {
		t.Fatalf("login with original password = %+v", got)
	}
}

func TestSMSLoginCreatesAccountOnlyAfterValidCode(t *testing.T) {
	f := newFixture(t)
	const passwordAttempt = `{"phone":"13800000000","password":"sample123"}`
	got, cookies := f.request(t, http.MethodPost, "/auth/login/password", passwordAttempt, nil)
	if got.SubCode != httpx.SubBadCredentials || len(cookies) != 0 || f.accounts.row != nil {
		t.Fatalf("password login before account creation = %+v, cookies=%d", got, len(cookies))
	}
	got, cookies = f.request(t, http.MethodPost, "/auth/login/sms", `{"phone":"13800000000","code":"invalid"}`, nil)
	if got.SubCode != httpx.SubSMSCodeInvalid || len(cookies) != 0 || f.accounts.row != nil {
		t.Fatalf("invalid SMS login = %+v, cookies=%d", got, len(cookies))
	}
	for i := 0; i < 2; i++ {
		got, cookies = f.request(t, http.MethodPost, "/auth/login/sms", `{"phone":"13800000000","code":"123456"}`, nil)
		if got.Code != 200 || len(cookies) != 1 || cookies[0].Name != usersession.CookieName ||
			string(got.Data) != `{"account_id":"9007199254740993","phone":"13800000000","has_password":false}` {
			t.Fatalf("SMS login %d = %+v, cookies=%d", i, got, len(cookies))
		}
	}
	got, cookies = f.request(t, http.MethodPost, "/auth/login/password", passwordAttempt, nil)
	if got.SubCode != httpx.SubBadCredentials || len(cookies) != 0 {
		t.Fatalf("password login before setting a password = %+v, cookies=%d", got, len(cookies))
	}
}

func TestSiteSessionOriginsChangeWithoutRestart(t *testing.T) {
	origins := []string{"https://first.example.com"}
	f := newFixture(t, origins...)
	check := func(host, want string) {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/auth/site-session", nil)
		req.Header.Set("Origin", host)
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != want {
			t.Fatalf("allowed origin %q, want %q", got, want)
		}
	}
	old := origins[0]
	check(old, old)
	origins[0] = "https://next.example.com"
	check(old, "")
	check(origins[0], origins[0])
}

func TestPublicSiteSession(t *testing.T) {
	const origin = "https://www.example.com"
	f := newFixture(t, origin)
	check := func(path, requestOrigin string, cookie *http.Cookie) (*httptest.ResponseRecorder, response) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil)
		if requestOrigin != "" {
			req.Header.Set("Origin", requestOrigin)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		var body response
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", w.Body, err)
		}
		return w, body
	}
	const path = "/auth/site-session"
	w, body := check(path, origin, nil)
	if body.SubCode != httpx.SubNotLoggedIn || w.Header().Get("Access-Control-Allow-Origin") != origin ||
		w.Header().Get("Access-Control-Allow-Credentials") != "true" || w.Header().Get("Vary") != "Origin" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("anonymous session = %+v, headers=%v", body, w.Header())
	}
	session := f.loginSMS(t)
	w, body = check(path, origin, session)
	if body.Code != 200 || string(body.Data) != `{"phone_masked":"138****0000"}` || len(w.Result().Cookies()) != 0 {
		t.Fatalf("active session = %+v, headers=%v", body, w.Header())
	}
	updated, _ := f.request(t, http.MethodPut, "/auth/nickname", `{"nickname":" 李小满 "}`, nil)
	if updated.SubCode != httpx.SubNotLoggedIn {
		t.Fatalf("anonymous nickname update = %+v", updated)
	}
	updated, _ = f.request(t, http.MethodPut, "/auth/nickname", `{"nickname":" 李小满 "}`, session)
	if updated.Code != 200 || string(updated.Data) != `{"nickname":"李小满"}` {
		t.Fatalf("nickname update = %+v", updated)
	}
	_, body = check(path, origin, session)
	if body.Code != 200 || string(body.Data) != `{"nickname":"李小满","phone_masked":"138****0000"}` {
		t.Fatalf("site session with nickname = %+v", body)
	}
	for _, other := range []string{"", "null", "https://other.example.com", origin + ".invalid"} {
		w, body = check(path, other, session)
		if body.Code != http.StatusForbidden || w.Header().Get("Access-Control-Allow-Origin") != "" || len(body.Data) != 0 {
			t.Fatalf("origin %q = %+v, headers=%v", other, body, w.Header())
		}
	}
	w, body = check("/auth/me", origin, session)
	if body.Code != 200 || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("CORS must be scoped to the site session endpoint, got headers=%v", w.Header())
	}
	if !strings.Contains(string(body.Data), `"nickname":"李小满"`) {
		t.Fatalf("current account nickname = %+v", body)
	}
	f.request(t, http.MethodPut, "/auth/nickname", `{"nickname":""}`, session)
	_, body = check(path, origin, session)
	if body.Code != 200 || string(body.Data) != `{"phone_masked":"138****0000"}` {
		t.Fatalf("site session after clearing nickname = %+v", body)
	}
	f.request(t, http.MethodPost, "/auth/logout", "", session)
	_, body = check(path, origin, session)
	if body.SubCode != httpx.SubNotLoggedIn {
		t.Fatalf("logged-out session = %+v", body)
	}
}

func TestSMSLoginPasswordResetAndLogout(t *testing.T) {
	f := newFixture(t)
	first := f.loginSMS(t)
	second := f.loginSMS(t)
	res, cookies := f.request(t, http.MethodGet, "/auth/me", "", first)
	if res.Code != 200 || string(res.Data) != `{"account_id":"9007199254740993","phone":"13800000000","has_password":false}` ||
		len(cookies) != 1 || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("me = %s, cookies=%v", res.Data, cookies)
	}
	res, _ = f.request(t, http.MethodPost, "/auth/password", `{"phone":"13800000000","code":"123456","new_password":"newpass"}`, nil)
	if res.Code != 200 || !strings.HasPrefix(f.codes.verified, sms.SceneResetPassword+":") {
		t.Fatalf("reset = %+v, verification %q", res, f.codes.verified)
	}
	for _, stale := range []*http.Cookie{first, second} {
		res, _ = f.request(t, http.MethodGet, "/auth/me", "", stale)
		if res.SubCode != httpx.SubNotLoggedIn {
			t.Fatalf("old session = %+v", res)
		}
	}
	res, cookies = f.request(t, http.MethodPost, "/auth/login/password", `{"phone":"13800000000","password":"newpass"}`, nil)
	if res.Code != 200 || len(cookies) != 1 {
		t.Fatalf("password login = %+v, %v", res, cookies)
	}
	fresh := cookies[0]
	res, cookies = f.request(t, http.MethodPost, "/auth/logout", "", fresh)
	if res.Code != 200 || len(cookies) != 1 || cookies[0].MaxAge >= 0 {
		t.Fatalf("logout = %+v, %v", res, cookies)
	}
	res, _ = f.request(t, http.MethodGet, "/auth/me", "", fresh)
	if res.SubCode != httpx.SubNotLoggedIn {
		t.Fatalf("logged-out session = %+v", res)
	}
	if len(f.logs.rows) != 1 {
		t.Fatalf("expected only a password audit, got %v", f.logs.rows)
	}
	record := f.logs.rows[0]
	if record.Action != oplog.ActionAccountPassword || record.Result != oplog.ResultSuccess || record.Actor.Name != account.MaskPhone(phone) || record.Detail != nil {
		t.Fatalf("password reset audit %+v", record)
	}
}

func TestPasswordRecoveryKeepsOtherAccountCookie(t *testing.T) {
	f := newFixture(t)
	f.loginSMS(t)
	otherSessions := usersession.NewStore(f.sessionCache)
	id, err := otherSessions.Create(t.Context(), 9007199254740994, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	other := &http.Cookie{Name: usersession.CookieName, Value: id}
	res, cookies := f.request(t, http.MethodPost, "/auth/password", `{"phone":"13800000000","code":"123456","new_password":"newpass"}`, other)
	if res.Code != http.StatusOK || len(cookies) != 0 {
		t.Fatalf("recovery = %+v, other account cookie changed: %v", res, cookies)
	}
	if accountID, _, err := otherSessions.Resolve(t.Context(), id); err != nil || accountID != 9007199254740994 {
		t.Fatalf("other account session = %d, %v", accountID, err)
	}
}

func TestSMSLoginRejectsVersionChangeAfterCodeVerification(t *testing.T) {
	f := newFixture(t)
	f.loginSMS(t)
	f.codes.verifyHook = func() { f.accounts.row.SessionVersion++ }
	res, cookies := f.request(t, http.MethodPost, "/auth/login/sms", `{"phone":"13800000000","code":"123456"}`, nil)
	if res.SubCode != httpx.SubSMSCodeInvalid || len(cookies) != 0 {
		t.Fatalf("stale SMS login = %+v, cookies %v", res, cookies)
	}
}

func TestPasswordLockDoesNotBlockSMSLogin(t *testing.T) {
	f := newFixture(t)
	hash, err := adminuser.HashPassword("right-secret")
	if err != nil {
		t.Fatal(err)
	}
	f.accounts.row = &account.Account{ID: 1, Phone: phone, Status: account.StatusActive, PasswordHash: hash}
	for i := 1; i <= 10; i++ {
		res, _ := f.request(t, http.MethodPost, "/auth/login/password", `{"phone":"13800000000","password":"wrong-secret"}`, nil)
		want := httpx.SubBadCredentials
		if i == 10 {
			want = httpx.SubPasswordLocked
		}
		if res.SubCode != want {
			t.Fatalf("attempt %d = %+v, want %d", i, res, want)
		}
	}
	f.loginSMS(t)
	res, _ := f.request(t, http.MethodPost, "/auth/login/password", `{"phone":"13800000000","password":"right-secret"}`, nil)
	if res.SubCode != httpx.SubPasswordLocked {
		t.Fatalf("locked correct password = %+v", res)
	}
}

func TestTenantQuotaAndList(t *testing.T) {
	f := newFixture(t)
	login := f.loginSMS(t)
	f.settings.TenantQuotaDefault = 0
	res, _ := f.request(t, http.MethodPost, "/tenants", `{"name":"华翠"}`, login)
	if res.SubCode != httpx.SubTenantQuotaExceeded {
		t.Fatalf("global quota = %+v", res)
	}
	override := 1
	f.accounts.row.TenantQuota = &override
	res, _ = f.request(t, http.MethodPost, "/tenants", `{"name":"华翠"}`, login)
	if res.Code != 201 || !strings.Contains(string(res.Data), `"tenant_id":"9007199254740994"`) {
		t.Fatalf("create = %+v, data=%s", res, res.Data)
	}
	res, _ = f.request(t, http.MethodGet, "/tenants", "", login)
	if res.Code != 200 || string(res.Data) != `[{"tenant_id":"9007199254740994","name":"华翠","status":1,"role":"owner","identifier":"","remark":""}]` {
		t.Fatalf("list = %+v, data=%s", res, res.Data)
	}
	f.accounts.row.Status = account.StatusDisabled
	res, _ = f.request(t, http.MethodGet, "/tenants", "", login)
	if res.SubCode != httpx.SubNotLoggedIn {
		t.Fatalf("disabled session = %+v", res)
	}
}

func TestTenantCreationReturnsIdentifierAndRemark(t *testing.T) {
	f := newFixture(t)
	login := f.loginSMS(t)
	got, _ := f.request(t, http.MethodPost, "/tenants",
		`{"name":"运营团队","identifier":"Team_1-ops","remark":"小程序运营"}`, login)
	if got.Code != 201 || !strings.Contains(string(got.Data), `"identifier":"Team_1-ops"`) ||
		!strings.Contains(string(got.Data), `"remark":"小程序运营"`) {
		t.Fatalf("create = %+v, data=%s", got, got.Data)
	}
}

func TestTenantCreationFieldErrors(t *testing.T) {
	f := newFixture(t)
	login := f.loginSMS(t)
	tests := []struct {
		err     error
		subCode int
	}{
		{tenant.ErrInvalidIdentifier, httpx.SubTenantIdentifierInvalid},
		{tenant.ErrInvalidRemark, httpx.SubTenantRemarkInvalid},
		{tenant.ErrIdentifierTaken, httpx.SubTenantIdentifierTaken},
	}
	for _, test := range tests {
		f.tenants.createErr = test.err
		got, _ := f.request(t, http.MethodPost, "/tenants", `{"name":"运营团队"}`, login)
		if got.SubCode != test.subCode {
			t.Errorf("%v: subCode = %d, want %d", test.err, got.SubCode, test.subCode)
		}
	}
}

func TestPasswordResetRevokesSessionsWhenCacheCleanupFails(t *testing.T) {
	f := newFixture(t)
	old := f.loginSMS(t)
	f.sessionCache.fail = true
	res, _ := f.request(t, http.MethodPost, "/auth/password",
		`{"phone":"13800000000","code":"123456","new_password":"newpass"}`, nil)
	if res.Code != 200 {
		t.Errorf("password update = %+v", res)
	}
	res, _ = f.request(t, http.MethodGet, "/auth/me", "", old)
	if res.SubCode != httpx.SubNotLoggedIn {
		t.Errorf("old session after reset = %+v", res)
	}
	fresh := f.loginSMS(t)
	res, _ = f.request(t, http.MethodGet, "/auth/me", "", fresh)
	if res.Code != 200 {
		t.Errorf("new session after reset = %+v", res)
	}
}

func TestResetSMSResponseDoesNotWaitForProvider(t *testing.T) {
	f := newFixture(t)
	f.accounts.row = &account.Account{ID: 1, Phone: phone, Status: account.StatusActive}
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	f.codes.sendHook = func() { close(entered); <-release }
	f.codes.sendErr = sms.ErrTooFrequent
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/sms-code",
		strings.NewReader(`{"phone":"13800000000","scene":"reset_password","captcha_value":"ABCD"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { defer close(done); f.router.ServeHTTP(w, req) }()
	select {
	case <-done:
		if !strings.Contains(w.Body.String(), `"code":200`) {
			t.Fatalf("reset response = %s", w.Body.String())
		}
	case <-time.After(time.Second):
		t.Fatal("reset response waited for SMS provider")
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("registered account did not attempt SMS delivery")
	}
}

func TestConcurrentPasswordAttemptDoesNotStartAnotherCheck(t *testing.T) {
	f := newFixture(t)
	entered, release := make(chan struct{}, 2), make(chan struct{})
	f.accounts.lookupHook = func() { entered <- struct{}{}; <-release }
	body := `{"phone":"13800000000","password":"wrong-secret"}`
	start := func() <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login/password", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			f.router.ServeHTTP(w, req)
			done <- w
		}()
		return done
	}
	first := start()
	defer func() { close(release); <-first }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first attempt did not reach database")
	}
	select {
	case w := <-start():
		if !strings.Contains(w.Body.String(), `"subCode":42901`) {
			t.Fatalf("concurrent attempt = %s", w.Body.String())
		}
	case <-time.After(time.Second):
		t.Fatal("concurrent attempt also entered credential check")
	}
}

type fakeAccounts struct {
	row        *account.Account
	lookupHook func()
}

func (f *fakeAccounts) GetByID(_ context.Context, id int64) (*account.Account, error) {
	if f.row == nil || f.row.ID != id {
		return nil, account.ErrNotFound
	}
	copy := *f.row
	return &copy, nil
}
func (f *fakeAccounts) GetByPhone(ctx context.Context, phone string) (*account.Account, error) {
	if f.lookupHook != nil {
		f.lookupHook()
	}
	if f.row == nil || f.row.Phone != phone {
		return nil, account.ErrNotFound
	}
	return f.GetByID(ctx, f.row.ID)
}
func (f *fakeAccounts) Create(ctx context.Context, phone, hash, nickname string) (*account.Account, error) {
	if f.row != nil {
		return nil, account.ErrPhoneExists
	}
	f.row = &account.Account{ID: 9007199254740993, Phone: phone, Status: account.StatusActive, PasswordHash: hash, Nickname: nickname}
	return f.GetByID(ctx, f.row.ID)
}
func (f *fakeAccounts) UpdatePassword(_ context.Context, current *account.Account, hash string) error {
	if current.SessionVersion != f.row.SessionVersion {
		return account.ErrCredentialChanged
	}
	f.row.PasswordHash = hash
	f.row.SessionVersion++
	return nil
}
func (f *fakeAccounts) UpdatePhone(_ context.Context, current *account.Account, phone string) error {
	if current.SessionVersion != f.row.SessionVersion {
		return account.ErrCredentialChanged
	}
	f.row.Phone = phone
	f.row.SessionVersion++
	return nil
}
func (f *fakeAccounts) UpdateNickname(_ context.Context, _ int64, nickname string) error {
	f.row.Nickname = nickname
	return nil
}
func (*fakeAccounts) TouchLogin(context.Context, int64, string) error { return nil }

type fakeCaptcha struct{}

func (fakeCaptcha) Challenge(context.Context) (captcha.Challenge, error) {
	return captcha.Challenge{Provider: "image", CaptchaID: "challenge", Image: "png"}, nil
}
func (fakeCaptcha) Verify(_ context.Context, _, value, _ string) error {
	if value != "ABCD" {
		return captcha.ErrInvalid
	}
	return nil
}

type fakeSMS struct {
	sent, verified string
	sendErr        error
	sendHook       func()
	verifyHook     func()
}

func (f *fakeSMS) Send(_ context.Context, _, scene, _ string) error {
	if f.sendHook != nil {
		f.sendHook()
	}
	f.sent = scene
	return f.sendErr
}
func (f *fakeSMS) Verify(_ context.Context, _, scene, code string) error {
	f.verified = scene
	if code != "123456" {
		return sms.ErrInvalidCode
	}
	if f.verifyHook != nil {
		f.verifyHook()
	}
	return nil
}

type fakeSettings struct{ row *platformsetting.Settings }

type failingIndexCache struct {
	cache.Cache
	fail bool
}

func (c *failingIndexCache) DelIndex(ctx context.Context, index string) error {
	if c.fail {
		return errors.New("simulated index failure")
	}
	return c.Cache.DelIndex(ctx, index)
}

func (f fakeSettings) TenantQuotaDefault(context.Context) (int, error) {
	return f.row.TenantQuotaDefault, nil
}

type fakeTenants struct {
	list      []tenant.Membership
	createErr error
}

func (f *fakeTenants) Create(_ context.Context, p tenant.CreateParams) (*tenant.Tenant, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	if *p.SelfServiceQuota <= len(f.list) {
		return nil, tenant.ErrQuotaExceeded
	}
	tn := tenant.Tenant{ID: 9007199254740994, Name: p.Name, Identifier: p.Identifier, Remark: p.Remark, Status: tenant.StatusActive}
	f.list = append(f.list, tenant.Membership{Tenant: tn, Role: tenantperm.RoleOwner})
	return &tn, nil
}
func (f *fakeTenants) ListMemberships(context.Context, int64) ([]tenant.Membership, error) {
	return f.list, nil
}
