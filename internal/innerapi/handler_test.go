package innerapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/innerapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/openaccount"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

type fakeComponentToken struct {
	value string
	err   error
}

func (f *fakeComponentToken) Token(context.Context) (string, error) { return f.value, f.err }

type fakeAuthorizerToken struct {
	value string
	err   error
}

func (f *fakeAuthorizerToken) Token(context.Context, string) (string, error) {
	return f.value, f.err
}

func newAPI(ctp innerapi.ComponentTokenProvider, atp innerapi.AuthorizerTokenProvider) *gin.Engine {
	r := gin.New()
	api := innerapi.New(innerapi.Deps{
		ComponentToken:  ctp,
		AuthorizerToken: atp,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	api.Register(r.Group("/inner"))
	return r
}

// 下游解析的就是这个信封：code=0 取 data.token，code!=0 按失败处理。
func TestComponentAccessTokenSuccess(t *testing.T) {
	r := newAPI(&fakeComponentToken{value: "ctok"}, nil)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/component-access-token", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	want := `{"code":0,"msg":"","data":{"token":"ctok"}}`
	if got := w.Body.String(); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

// ticket 未就绪必须返回 1001，而不是空 token 假装成功——
// 否则故障会静默扩散到所有微信调用上。
func TestComponentAccessTokenTicketNotReady(t *testing.T) {
	r := newAPI(&fakeComponentToken{err: component.ErrTicketNotReady}, nil)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/component-access-token", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":1001`) {
		t.Fatalf("body = %s, want code 1001", body)
	}
	if !strings.Contains(body, `"data":null`) {
		t.Fatalf("body = %s, want data null", body)
	}
}

func TestComponentAccessTokenUpstreamFailure(t *testing.T) {
	r := newAPI(&fakeComponentToken{err: errors.New("wechat down")}, nil)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/component-access-token", nil))

	if !strings.Contains(w.Body.String(), `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", w.Body.String())
	}
}

// I6: 微信 APIError 的 errcode/errmsg 是下游运维定位故障的唯一信号（设计 §10），
// 必须透传进 msg；APIError.Error() 不含凭据，可安全外传。
func TestComponentAccessTokenAPIErrorIncludesErrCode(t *testing.T) {
	r := newAPI(&fakeComponentToken{err: &wxopen.APIError{ErrCode: 40001, ErrMsg: "invalid credential"}}, nil)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/component-access-token", nil))

	body := w.Body.String()
	if !strings.Contains(body, "errcode=40001") || !strings.Contains(body, "invalid credential") {
		t.Fatalf("body = %s, want 含 errcode=40001 与 errmsg", body)
	}
}

// 非 APIError 的内部错误仍必须走固定文案，不能把内部错误原文外传——那可能含
// 内部细节甚至凭据（C1 修复前的教训）。
func TestComponentAccessTokenNonAPIErrorUsesFixedMessage(t *testing.T) {
	r := newAPI(&fakeComponentToken{err: errors.New("dial tcp 10.0.0.1:443: connect: connection refused")}, nil)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/component-access-token", nil))

	body := w.Body.String()
	if strings.Contains(body, "10.0.0.1") {
		t.Fatalf("body = %s, 不应包含内部错误原文", body)
	}
	if !strings.Contains(body, `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", body)
	}
}

// 凭据不得出现在返回给调用方的错误信息里。
func TestErrorMessageDoesNotLeakToken(t *testing.T) {
	r := newAPI(&fakeComponentToken{err: errors.New("failed with token=SUPERSECRETVALUE")}, nil)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/component-access-token", nil))

	if strings.Contains(w.Body.String(), "SUPERSECRETVALUE") {
		t.Fatalf("响应体泄露了上游错误原文: %s", w.Body.String())
	}
}

// 下游解析的就是这个信封：code=0 取 data.token，code!=0 按失败处理。
func TestAuthorizerAccessTokenSuccess(t *testing.T) {
	r := newAPI(nil, &fakeAuthorizerToken{value: "atok"})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer-access-token?appid=wxauthid", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	want := `{"code":0,"msg":"","data":{"token":"atok"}}`
	if got := w.Body.String(); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

// 缺 appid 是调用方的参数错误，必须返回 1004，且不能碰 AuthorizerToken.Token。
func TestAuthorizerAccessTokenMissingAppID(t *testing.T) {
	r := newAPI(nil, &fakeAuthorizerToken{value: "should-not-be-used"})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer-access-token", nil))

	body := w.Body.String()
	if !strings.Contains(body, `"code":1004`) {
		t.Fatalf("body = %s, want code 1004", body)
	}
	if !strings.Contains(body, `"data":null`) {
		t.Fatalf("body = %s, want data null", body)
	}
}

// 本地没有该授权方的 refresh_token（未授权）必须返回 1002，
// 而不是 1003——调用方要能区分"需要重新授权"与"微信接口偶发故障"。
func TestAuthorizerAccessTokenNeedReauth(t *testing.T) {
	r := newAPI(nil, &fakeAuthorizerToken{err: authorizer.ErrNeedReauth})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer-access-token?appid=wxauthid", nil))

	if !strings.Contains(w.Body.String(), `"code":1002`) {
		t.Fatalf("body = %s, want code 1002", w.Body.String())
	}
}

// component_access_token 都没有，自然也换不了 authorizer token——1001，不是 1003。
func TestAuthorizerAccessTokenTicketNotReady(t *testing.T) {
	r := newAPI(nil, &fakeAuthorizerToken{err: component.ErrTicketNotReady})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer-access-token?appid=wxauthid", nil))

	if !strings.Contains(w.Body.String(), `"code":1001`) {
		t.Fatalf("body = %s, want code 1001", w.Body.String())
	}
}

// I6: authorizerAccessToken 同样必须把 APIError 的 errcode/errmsg 透传进 msg。
func TestAuthorizerAccessTokenAPIErrorIncludesErrCode(t *testing.T) {
	r := newAPI(nil, &fakeAuthorizerToken{err: &wxopen.APIError{ErrCode: 42001, ErrMsg: "access_token expired"}})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer-access-token?appid=wxauthid", nil))

	body := w.Body.String()
	if !strings.Contains(body, "errcode=42001") {
		t.Fatalf("body = %s, want 含 errcode=42001", body)
	}
}

// I5: appid 直接拼进缓存/锁键（wxcp:authz:token:<appid> 与 wxcp:lock:authz:token:<appid>），
// 必须校验格式：既防止任意笔误在 refresherFor 的 map 里永久占位，也防止用特殊字符
// 撞破缓存键与锁键的命名空间隔离（如试图用 "lock:wxABC" 撞 wxABC 的锁键）。
func TestAuthorizerAccessTokenInvalidAppIDFormat(t *testing.T) {
	cases := []string{
		"lock:wxabc",            // 试图撞破缓存/锁键命名空间
		"wx abc",                // 空格
		"wx/../abc",             // 路径穿越形态
		strings.Repeat("a", 33), // 超出 32 位上限
	}
	for _, appID := range cases {
		t.Run(appID, func(t *testing.T) {
			r := newAPI(nil, &fakeAuthorizerToken{value: "should-not-be-used"})

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet,
				"/inner/authorizer-access-token?appid="+url.QueryEscape(appID), nil)
			r.ServeHTTP(w, req)

			body := w.Body.String()
			if !strings.Contains(body, `"code":1004`) {
				t.Fatalf("appid=%q: body = %s, want code 1004", appID, body)
			}
			if !strings.Contains(body, `"data":null`) {
				t.Fatalf("appid=%q: body = %s, want data null", appID, body)
			}
		})
	}
}

func TestAuthorizerAccessTokenUpstreamFailure(t *testing.T) {
	r := newAPI(nil, &fakeAuthorizerToken{err: errors.New("wechat down: token=SUPERSECRETVALUE")})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer-access-token?appid=wxauthid", nil))

	body := w.Body.String()
	if !strings.Contains(body, `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", body)
	}
	if strings.Contains(body, "SUPERSECRETVALUE") {
		t.Fatalf("响应体泄露了上游错误原文: %s", body)
	}
}

// ---- Task 7: auth-url / auth-callback / authorizer / code2session ----

type fakeAuthFlow struct {
	preAuthCode   string
	preAuthErr    error
	preAuthCalls  int
	completeAppID string
	completeErr   error
	completeCalls int
	lastAuthCode  string
}

func (f *fakeAuthFlow) PreAuthCode(context.Context) (string, error) {
	f.preAuthCalls++
	return f.preAuthCode, f.preAuthErr
}

func (f *fakeAuthFlow) CompleteAuthorization(_ context.Context, authCode string) (string, error) {
	f.completeCalls++
	f.lastAuthCode = authCode
	return f.completeAppID, f.completeErr
}

type fakeProfileProvider struct {
	profile *authorizer.Profile
	err     error
	calls   int
}

func (f *fakeProfileProvider) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	f.calls++
	return f.profile, f.err
}

type fakeSessionProvider struct {
	result  *wxopen.SessionResult
	err     error
	calls   int
	lastApp string
	lastJS  string
}

func (f *fakeSessionProvider) Code2Session(_ context.Context, authorizerAppID, jsCode string) (*wxopen.SessionResult, error) {
	f.calls++
	f.lastApp = authorizerAppID
	f.lastJS = jsCode
	return f.result, f.err
}

// newFullAPI 构造一个可注入任意 Deps 字段的 API——比 newAPI 更灵活，
// 供 Task 7 新增的四个端点测试使用。Logger 为空时补一个丢弃日志的默认值。
func newFullAPI(d innerapi.Deps) *gin.Engine {
	if d.Logger == nil {
		d.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	r := gin.New()
	api := innerapi.New(d)
	api.Register(r.Group("/inner"))
	return r
}

// innerResp 是 /inner 信封的通用解码结构，Data 延迟解析成具体类型。
type innerResp struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func decodeInner(t *testing.T, body string) innerResp {
	t.Helper()
	var r innerResp
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("解析响应体失败: %v, body=%s", err, body)
	}
	return r
}

// --- GET /inner/auth-url ---

func TestAuthURLSuccess(t *testing.T) {
	af := &fakeAuthFlow{preAuthCode: "pac123"}
	r := newFullAPI(innerapi.Deps{AuthFlow: af, ComponentAppID: func() string { return "wxcomp" }})

	w := httptest.NewRecorder()
	q := url.Values{
		"redirect_uri": {"https://example.com/cb?a=1&b=2"},
		"auth_type":    {"3"},
		"kind":         {"pc"},
	}
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/auth-url?"+q.Encode(), nil))

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	resp := decodeInner(t, w.Body.String())
	if resp.Code != 0 {
		t.Fatalf("code = %d, want 0, msg=%s", resp.Code, resp.Msg)
	}
	var data struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		t.Fatalf("解析 data 失败: %v", err)
	}
	u, err := url.Parse(data.URL)
	if err != nil {
		t.Fatalf("url 不是合法链接: %v, url=%s", err, data.URL)
	}
	if !strings.HasPrefix(data.URL, "https://mp.weixin.qq.com/") {
		t.Fatalf("url = %s, want https://mp.weixin.qq.com/ 前缀", data.URL)
	}
	qs := u.Query()
	if qs.Get("component_appid") != "wxcomp" {
		t.Fatalf("component_appid = %q, want wxcomp", qs.Get("component_appid"))
	}
	if qs.Get("pre_auth_code") != "pac123" {
		t.Fatalf("pre_auth_code = %q, want pac123", qs.Get("pre_auth_code"))
	}
	if qs.Get("auth_type") != "3" {
		t.Fatalf("auth_type = %q, want 3", qs.Get("auth_type"))
	}
	if qs.Get("redirect_uri") != "https://example.com/cb?a=1&b=2" {
		t.Fatalf("redirect_uri 解码后 = %q", qs.Get("redirect_uri"))
	}
	if af.preAuthCalls != 1 {
		t.Fatalf("PreAuthCode calls = %d, want 1", af.preAuthCalls)
	}
}

func TestAuthURLMissingRedirectURI(t *testing.T) {
	af := &fakeAuthFlow{preAuthCode: "pac123"}
	r := newFullAPI(innerapi.Deps{AuthFlow: af, ComponentAppID: func() string { return "wxcomp" }})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/auth-url?auth_type=1&kind=pc", nil))

	body := w.Body.String()
	if !strings.Contains(body, `"code":1004`) {
		t.Fatalf("body = %s, want code 1004", body)
	}
	if af.preAuthCalls != 0 {
		t.Fatalf("参数缺失时不应调用 PreAuthCode, calls = %d", af.preAuthCalls)
	}
}

func TestAuthURLInvalidAuthType(t *testing.T) {
	cases := []string{"0", "4", "abc", ""}
	for _, at := range cases {
		t.Run(at, func(t *testing.T) {
			af := &fakeAuthFlow{preAuthCode: "pac123"}
			r := newFullAPI(innerapi.Deps{AuthFlow: af, ComponentAppID: func() string { return "wxcomp" }})

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet,
				"/inner/auth-url?redirect_uri="+url.QueryEscape("https://e.com")+"&auth_type="+url.QueryEscape(at)+"&kind=pc", nil)
			r.ServeHTTP(w, req)

			body := w.Body.String()
			if !strings.Contains(body, `"code":1004`) {
				t.Fatalf("auth_type=%q: body = %s, want code 1004", at, body)
			}
			if af.preAuthCalls != 0 {
				t.Fatalf("auth_type=%q: 参数非法时不应调用 PreAuthCode", at)
			}
		})
	}
}

func TestAuthURLInvalidKind(t *testing.T) {
	cases := []string{"web", "", "PC"}
	for _, kind := range cases {
		t.Run(kind, func(t *testing.T) {
			af := &fakeAuthFlow{preAuthCode: "pac123"}
			r := newFullAPI(innerapi.Deps{AuthFlow: af, ComponentAppID: func() string { return "wxcomp" }})

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet,
				"/inner/auth-url?redirect_uri="+url.QueryEscape("https://e.com")+"&auth_type=1&kind="+url.QueryEscape(kind), nil)
			r.ServeHTTP(w, req)

			body := w.Body.String()
			if !strings.Contains(body, `"code":1004`) {
				t.Fatalf("kind=%q: body = %s, want code 1004", kind, body)
			}
			if af.preAuthCalls != 0 {
				t.Fatalf("kind=%q: 参数非法时不应调用 PreAuthCode", kind)
			}
		})
	}
}

func TestAuthURLPreAuthCodeTicketNotReady(t *testing.T) {
	af := &fakeAuthFlow{preAuthErr: component.ErrTicketNotReady}
	r := newFullAPI(innerapi.Deps{AuthFlow: af, ComponentAppID: func() string { return "wxcomp" }})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/inner/auth-url?redirect_uri="+url.QueryEscape("https://e.com")+"&auth_type=1&kind=pc", nil)
	r.ServeHTTP(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"code":1001`) {
		t.Fatalf("body = %s, want code 1001", body)
	}
}

func TestAuthURLPreAuthCodeUpstreamFailure(t *testing.T) {
	af := &fakeAuthFlow{preAuthErr: errors.New("wechat down: token=SUPERSECRETVALUE")}
	r := newFullAPI(innerapi.Deps{AuthFlow: af, ComponentAppID: func() string { return "wxcomp" }})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/inner/auth-url?redirect_uri="+url.QueryEscape("https://e.com")+"&auth_type=1&kind=pc", nil)
	r.ServeHTTP(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", body)
	}
	if strings.Contains(body, "SUPERSECRETVALUE") {
		t.Fatalf("响应体泄露了上游错误原文: %s", body)
	}
}

// componentAppID 未配置（部署配置问题）导致 BuildAuthURL 第二步失败，
// 也必须映射 1003——契约要求"两步任一失败都返 1003"。
func TestAuthURLBuildFailureMapsTo1003(t *testing.T) {
	af := &fakeAuthFlow{preAuthCode: "pac123"}
	r := newFullAPI(innerapi.Deps{AuthFlow: af, ComponentAppID: func() string { return "" }})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet,
		"/inner/auth-url?redirect_uri="+url.QueryEscape("https://e.com")+"&auth_type=1&kind=pc", nil)
	r.ServeHTTP(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", body)
	}
}

// --- POST /inner/auth-callback ---

func TestAuthCallbackSuccess(t *testing.T) {
	af := &fakeAuthFlow{completeAppID: "wxauthid"}
	r := newFullAPI(innerapi.Deps{AuthFlow: af})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/inner/auth-callback",
		strings.NewReader(`{"auth_code":"AC123"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	want := `{"code":0,"msg":"","data":{"appid":"wxauthid"}}`
	if got := w.Body.String(); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if af.lastAuthCode != "AC123" {
		t.Fatalf("传给 CompleteAuthorization 的 authCode = %q, want AC123", af.lastAuthCode)
	}
}

func TestAuthCallbackMissingAuthCode(t *testing.T) {
	af := &fakeAuthFlow{completeAppID: "should-not-be-used"}
	r := newFullAPI(innerapi.Deps{AuthFlow: af})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/inner/auth-callback", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"code":1004`) {
		t.Fatalf("body = %s, want code 1004", body)
	}
	if af.completeCalls != 0 {
		t.Fatalf("缺 auth_code 时不应调用 CompleteAuthorization, calls = %d", af.completeCalls)
	}
}

func TestAuthCallbackTicketNotReady(t *testing.T) {
	af := &fakeAuthFlow{completeErr: component.ErrTicketNotReady}
	r := newFullAPI(innerapi.Deps{AuthFlow: af})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/inner/auth-callback", strings.NewReader(`{"auth_code":"AC123"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if !strings.Contains(w.Body.String(), `"code":1001`) {
		t.Fatalf("body = %s, want code 1001", w.Body.String())
	}
}

func TestAuthCallbackUpstreamFailureDoesNotLeak(t *testing.T) {
	af := &fakeAuthFlow{completeErr: errors.New("wechat down: token=SUPERSECRETVALUE")}
	r := newFullAPI(innerapi.Deps{AuthFlow: af})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/inner/auth-callback", strings.NewReader(`{"auth_code":"AC123"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", body)
	}
	if strings.Contains(body, "SUPERSECRETVALUE") {
		t.Fatalf("响应体泄露了上游错误原文: %s", body)
	}
}

// --- GET /inner/authorizer ---

func TestAuthorizerInfoSuccess(t *testing.T) {
	pp := &fakeProfileProvider{profile: &authorizer.Profile{
		ID:            999,
		AppID:         "wxauthid",
		AccountType:   2,
		NickName:      "测试小程序",
		HeadImg:       "https://img.example.com/x.png",
		UserName:      "gh_abc",
		Alias:         "myalias",
		PrincipalName: "示例公司",
		ServiceType:   2,
		VerifyType:    0,
		FuncIDs:       []int{1, 2, 3},
		RawInfo:       []byte(`{"raw":"data"}`),
		AuthStatus:    authorizer.AuthStatusAuthorized,
	}}
	r := newFullAPI(innerapi.Deps{AuthorizerProfile: pp})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer?appid=wxauthid", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	resp := decodeInner(t, body)
	if resp.Code != 0 {
		t.Fatalf("code = %d, want 0", resp.Code)
	}
	var data struct {
		AppID       string `json:"appid"`
		NickName    string `json:"nick_name"`
		AccountType int8   `json:"account_type"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		t.Fatalf("解析 data 失败: %v", err)
	}
	if data.AppID != "wxauthid" || data.NickName != "测试小程序" || data.AccountType != 2 {
		t.Fatalf("data 字段不符: %+v", data)
	}

	// [核心] 账号信息接口绝不能带出任何 token——响应体逐字段显式构造，
	// 不得直接序列化 *authorizer.Profile。这条断言若把实现改回
	// c.JSON(200, profile) 且 Profile 未来加了 token 字段，会立刻变红。
	lower := strings.ToLower(body)
	for _, forbidden := range []string{"token", "refresh_token", "access_token"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("响应体不应包含 %q: %s", forbidden, body)
		}
	}

	// [自审补强] authorizer.Profile 目前恰好没有 token 字段，仅凭上面这条
	// "不含 token 字样" 断言无法区分"逐字段构造"与"直接 c.JSON(200, profile)"——
	// 两种写法今天都不会泄露 token。真正把两者分开的信号是：Profile 的字段
	// 全部没打 json tag，若直接整体序列化，JSON key 会是原样的 Go 字段名
	// （"RawInfo"、"ID"、"AppID" 首字母大写），而不是这里手写的 snake_case
	// （"appid"、"nick_name"...）。按裸 map 解出 data 的原始 key 集合来验证：
	// 一旦有人把实现改回整体序列化，RawInfo/ID 这种不该外传的内部字段会原样
	// 出现在 key 里，这条断言会先变红。
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(resp.Data, &rawFields); err != nil {
		t.Fatalf("解析 data 为裸 map 失败: %v", err)
	}
	if _, ok := rawFields["RawInfo"]; ok {
		t.Fatalf("data 不应含 RawInfo（微信原文快照，不是账号信息字段）: %s", body)
	}
	if _, ok := rawFields["ID"]; ok {
		t.Fatalf("data 不应含内部数据库主键 ID: %s", body)
	}
	if _, ok := rawFields["appid"]; !ok {
		t.Fatalf("data 应含逐字段构造出的小写 key appid（说明确实手写了响应体，而非整体序列化 Profile）: %s", body)
	}
}

func TestAuthorizerInfoMissingAppID(t *testing.T) {
	pp := &fakeProfileProvider{profile: &authorizer.Profile{AppID: "should-not-be-used"}}
	r := newFullAPI(innerapi.Deps{AuthorizerProfile: pp})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer", nil))

	body := w.Body.String()
	if !strings.Contains(body, `"code":1004`) {
		t.Fatalf("body = %s, want code 1004", body)
	}
	if pp.calls != 0 {
		t.Fatalf("缺 appid 时不应调用 GetProfile, calls = %d", pp.calls)
	}
}

func TestAuthorizerInfoInvalidAppIDFormat(t *testing.T) {
	pp := &fakeProfileProvider{profile: &authorizer.Profile{AppID: "should-not-be-used"}}
	r := newFullAPI(innerapi.Deps{AuthorizerProfile: pp})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/inner/authorizer?appid="+url.QueryEscape("wx abc"), nil)
	r.ServeHTTP(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"code":1004`) {
		t.Fatalf("body = %s, want code 1004", body)
	}
	if pp.calls != 0 {
		t.Fatalf("appid 格式非法时不应调用 GetProfile, calls = %d", pp.calls)
	}
}

func TestAuthorizerInfoNotFound(t *testing.T) {
	pp := &fakeProfileProvider{err: authorizer.ErrNotFound}
	r := newFullAPI(innerapi.Deps{AuthorizerProfile: pp})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer?appid=wxauthid", nil))

	if !strings.Contains(w.Body.String(), `"code":1002`) {
		t.Fatalf("body = %s, want code 1002", w.Body.String())
	}
}

func TestAuthorizerInfoNeedReauth(t *testing.T) {
	pp := &fakeProfileProvider{err: authorizer.ErrNeedReauth}
	r := newFullAPI(innerapi.Deps{AuthorizerProfile: pp})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer?appid=wxauthid", nil))

	if !strings.Contains(w.Body.String(), `"code":1002`) {
		t.Fatalf("body = %s, want code 1002", w.Body.String())
	}
}

func TestAuthorizerInfoUpstreamFailureDoesNotLeak(t *testing.T) {
	pp := &fakeProfileProvider{err: errors.New("db down: token=SUPERSECRETVALUE")}
	r := newFullAPI(innerapi.Deps{AuthorizerProfile: pp})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/authorizer?appid=wxauthid", nil))

	body := w.Body.String()
	if !strings.Contains(body, `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", body)
	}
	if strings.Contains(body, "SUPERSECRETVALUE") {
		t.Fatalf("响应体泄露了上游错误原文: %s", body)
	}
}

// --- POST /inner/code2session ---

func TestCode2SessionSuccessReturnsSessionKeyButNeverLogsIt(t *testing.T) {
	var buf bytes.Buffer
	sp := &fakeSessionProvider{result: &wxopen.SessionResult{
		OpenID: "openid1", UnionID: "union1", SessionKey: "SECRETSESSIONKEY",
	}}
	r := newFullAPI(innerapi.Deps{
		Session: sp,
		Logger:  slog.New(slog.NewTextHandler(&buf, nil)),
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/inner/code2session",
		strings.NewReader(`{"appid":"wxauthid","js_code":"js123"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	// data 用 gin.H（map），encoding/json 序列化 map 时按 key 字母序排列，
	// 不是字面量里的插入顺序：openid < session_key < unionid。
	want := `{"code":0,"msg":"","data":{"openid":"openid1","session_key":"SECRETSESSIONKEY","unionid":"union1"}}`
	if got := w.Body.String(); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if sp.lastApp != "wxauthid" || sp.lastJS != "js123" {
		t.Fatalf("传给 Code2Session 的参数不符: appid=%q js_code=%q", sp.lastApp, sp.lastJS)
	}
	// session_key 是敏感值：允许作为该接口的正当返回值出现在响应体里（上面已断言），
	// 但绝不能进日志——就算成功路径记了 appid 这类无害信息，也不能捎带上它。
	if strings.Contains(buf.String(), "SECRETSESSIONKEY") {
		t.Fatalf("日志泄露了 session_key: %s", buf.String())
	}
}

func TestCode2SessionMissingParams(t *testing.T) {
	cases := []string{`{}`, `{"appid":"wxauthid"}`, `{"js_code":"js123"}`}
	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			sp := &fakeSessionProvider{result: &wxopen.SessionResult{OpenID: "should-not-be-used"}}
			r := newFullAPI(innerapi.Deps{Session: sp})

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/inner/code2session", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			r.ServeHTTP(w, req)

			respBody := w.Body.String()
			if !strings.Contains(respBody, `"code":1004`) {
				t.Fatalf("body=%s: resp = %s, want code 1004", body, respBody)
			}
			if sp.calls != 0 {
				t.Fatalf("body=%s: 参数缺失时不应调用 Code2Session, calls = %d", body, sp.calls)
			}
		})
	}
}

func TestCode2SessionInvalidAppIDFormat(t *testing.T) {
	sp := &fakeSessionProvider{result: &wxopen.SessionResult{OpenID: "should-not-be-used"}}
	r := newFullAPI(innerapi.Deps{Session: sp})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/inner/code2session",
		strings.NewReader(`{"appid":"wx abc","js_code":"js123"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"code":1004`) {
		t.Fatalf("body = %s, want code 1004", body)
	}
	if sp.calls != 0 {
		t.Fatalf("appid 格式非法时不应调用 Code2Session, calls = %d", sp.calls)
	}
}

func TestCode2SessionTicketNotReady(t *testing.T) {
	sp := &fakeSessionProvider{err: component.ErrTicketNotReady}
	r := newFullAPI(innerapi.Deps{Session: sp})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/inner/code2session",
		strings.NewReader(`{"appid":"wxauthid","js_code":"js123"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if !strings.Contains(w.Body.String(), `"code":1001`) {
		t.Fatalf("body = %s, want code 1001", w.Body.String())
	}
}

func TestCode2SessionErrorDoesNotLeakUpstreamOrLogJsCode(t *testing.T) {
	var buf bytes.Buffer
	sp := &fakeSessionProvider{err: errors.New("wechat down: token=SUPERSECRETVALUE")}
	r := newFullAPI(innerapi.Deps{
		Session: sp,
		Logger:  slog.New(slog.NewTextHandler(&buf, nil)),
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/inner/code2session",
		strings.NewReader(`{"appid":"wxauthid","js_code":"MYSECRETJSCODE"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	body := w.Body.String()
	if !strings.Contains(body, `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", body)
	}
	if strings.Contains(body, "SUPERSECRETVALUE") {
		t.Fatalf("响应体泄露了上游错误原文: %s", body)
	}
	// js_code 是本接口特有的敏感入参：handler 自己絶不能把它作为字段传给 Logger。
	// （沿用既有 handler 的做法，上游错误 err 本身允许原样记入服务端日志用于排障——
	// 只是不回传给调用方；这与 js_code/session_key 这类我们自己决定要不要打的字段不同。）
	if strings.Contains(buf.String(), "MYSECRETJSCODE") {
		t.Fatalf("日志泄露了 js_code: %s", buf.String())
	}
}

type loginProbe struct {
	recorded   bool
	captureErr error
	captured   bool
	attempted  bool
	session    *fakeSessionProvider
	saved      bool
}

func (p *loginProbe) RecordMPLogin(_ context.Context, sc openaccount.Scope, id string) error {
	p.recorded = sc.AppID == "wxA" && id == "oA"
	return errors.New("record failure")
}
func (p *loginProbe) Capture(context.Context, string) (openaccount.Scope, openaccount.Snapshot, error) {
	p.captured = true
	return openaccount.Scope{AppID: "wxA"}, openaccount.Snapshot{State: "bound", BindingID: "7", OpenAppID: "A"}, p.captureErr
}
func (p *loginProbe) SaveMP(_ context.Context, sc openaccount.Scope, snap openaccount.Snapshot, o, u string) error {
	p.attempted = true
	p.saved = p.session.calls == 1 && sc.AppID == "wxA" && snap.BindingID == "7" && o == "oA" && u == "u1"
	return errors.New("oA u1")
}
func TestUnionIDLogin(t *testing.T) {
	var buf bytes.Buffer
	p := &loginProbe{session: &fakeSessionProvider{result: &wxopen.SessionResult{OpenID: "oA", UnionID: "u1", SessionKey: "session"}}}
	r := newFullAPI(innerapi.Deps{Session: p.session, OpenAccounts: p, Logger: slog.New(slog.NewTextHandler(&buf, nil))})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/inner/code2session", strings.NewReader(`{"appid":"wxA","js_code":"js123"}`)))
	if !p.saved || w.Body.String() != `{"code":0,"msg":"","data":{"openid":"oA","session_key":"session","unionid":"u1"}}` || strings.Contains(buf.String(), "oA") || strings.Contains(buf.String(), "u1") {
		t.Fatal(p.saved, w.Body, buf.String())
	}
}

func TestUnionIDLoginCaptureTimeout(t *testing.T) {
	p := &loginProbe{captureErr: context.DeadlineExceeded, session: &fakeSessionProvider{result: &wxopen.SessionResult{OpenID: "oA", UnionID: "u1", SessionKey: "session"}}}
	r := newFullAPI(innerapi.Deps{Session: p.session, OpenAccounts: p, Logger: slog.Default()})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/inner/code2session", strings.NewReader(`{"appid":"wxA","js_code":"js123"}`)))
	if !p.captured || p.attempted || w.Body.String() != `{"code":0,"msg":"","data":{"openid":"oA","session_key":"session","unionid":"u1"}}` {
		t.Fatal(p.captured, p.attempted, w.Body)
	}
}

func TestUnionIDLoginWhitespace(t *testing.T) {
	p := &loginProbe{session: &fakeSessionProvider{result: &wxopen.SessionResult{OpenID: "oA", UnionID: "  ", SessionKey: "session"}}}
	r := newFullAPI(innerapi.Deps{Session: p.session, OpenAccounts: p, Logger: slog.Default()})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/inner/code2session", strings.NewReader(`{"appid":"wxA","js_code":"js123"}`)))
	if !p.recorded || !p.captured || p.attempted || w.Body.String() != `{"code":0,"msg":"","data":{"openid":"oA","session_key":"session","unionid":"  "}}` {
		t.Fatal(p.captured, p.attempted, w.Body)
	}
}
