package adminapi_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
)

const endpointPath = "/api/admin/v1/authorizers/wx1234567890abcdef/endpoint"
const endpointSecretPath = endpointPath + "/secret"

// endpointData 是四个端点的响应形状。
//
// [重要] Secret 与 SecretMasked 是两个**不同的字段名**，这不是冗余：
// 明文只在生成的那一次出现在 secret 里，任何 GET 只出 secret_masked。
// 字段名分开之后，「哪一次响应带了明文」在测试里是可断言的，不靠读 handler 猜。
type endpointData struct {
	AuthorizerAppID string `json:"authorizer_appid"`
	URL             string `json:"url"`
	Secret          string `json:"secret"`
	SecretMasked    string `json:"secret_masked"`
	Enabled         bool   `json:"enabled"`
}

func decodeEndpoint(t *testing.T, raw json.RawMessage) endpointData {
	t.Helper()
	var d endpointData
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("解 data 失败: %v, data = %s", err, raw)
	}
	return d
}

// 未配置时 GET 回 200 + data:null，**不是 404** ——
// 「还没配」是前端要正常渲染的一种页面状态（空表单），不是一次请求错误。
func TestGetEndpointReturnsNullWhenUnconfigured(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})

	e := decode(t, doAuthed(r, http.MethodGet, endpointPath, ""))
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}
	if s := strings.TrimSpace(string(e.Data)); s != "null" && s != "" {
		t.Fatalf("data = %s, want null", e.Data)
	}
}

// 首次 PUT：创建 + **明文返回密钥一次**。
func TestPutEndpointReturnsPlaintextSecretOnCreate(t *testing.T) {
	eps := &fakeEndpoints{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, endpoints: eps})

	e := decode(t, doAuthed(r, http.MethodPut, endpointPath,
		`{"url":"https://downstream.example/wx","enabled":true}`))
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}

	d := decodeEndpoint(t, e.Data)
	if d.Secret != testEndpointSecret {
		t.Fatalf("secret = %q, want 明文 %q（首次创建唯一一次）", d.Secret, testEndpointSecret)
	}
	if d.SecretMasked == testEndpointSecret {
		t.Fatal("secret_masked 出的是明文, want 掩码")
	}
	if d.URL != "https://downstream.example/wx" || !d.Enabled {
		t.Fatalf("url/enabled = %q/%v, want downstream.example/true", d.URL, d.Enabled)
	}
	if eps.lastURL != "https://downstream.example/wx" || !eps.lastEnabled {
		t.Fatalf("传到 service 的 url/enabled = %q/%v", eps.lastURL, eps.lastEnabled)
	}
}

// 第二次 PUT 是更新：响应里**根本没有 secret 这个键**（不是空串）。
// 前端据此决定要不要展开那块「关闭后无法再次查看」的明文卡片。
func TestPutEndpointOmitsSecretOnUpdate(t *testing.T) {
	eps := &fakeEndpoints{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, endpoints: eps})

	if e := decode(t, doAuthed(r, http.MethodPut, endpointPath,
		`{"url":"https://a.example/wx","enabled":true}`)); e.Code != http.StatusOK {
		t.Fatalf("首次 PUT code = %d, want 200", e.Code)
	}

	w := doAuthed(r, http.MethodPut, endpointPath, `{"url":"https://b.example/wx","enabled":false}`)
	e := decode(t, w)
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(e.Data, &keys); err != nil {
		t.Fatalf("解 data 失败: %v", err)
	}
	if _, ok := keys["secret"]; ok {
		t.Fatalf("更新的响应里有 secret 键, want 没有这个键。body = %s", w.Body.String())
	}
	if _, ok := keys["secret_masked"]; !ok {
		t.Fatal("更新的响应缺 secret_masked —— 界面上那一格会空掉")
	}
	if eps.lastEnabled {
		t.Fatal("enabled=false 没传下去")
	}
}

// enabled 省略时默认**启用**。用裸 bool 的话前端漏传就静默变成
// 「配好了但没开」，表现是消息一条都不下推而界面看着正常。
func TestPutEndpointDefaultsEnabledToTrue(t *testing.T) {
	eps := &fakeEndpoints{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, endpoints: eps})

	if e := decode(t, doAuthed(r, http.MethodPut, endpointPath,
		`{"url":"https://downstream.example/wx"}`)); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}
	if !eps.lastEnabled {
		t.Fatal("省略 enabled 时默认为 false, want true")
	}
}

// 非法地址回 400，且 message 里带**具体哪一条规则没过**。
func TestPutEndpointRejectsInvalidURL(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})

	e := decode(t, doAuthed(r, http.MethodPut, endpointPath, `{"url":"ftp://nope/x"}`))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, message = %s", e.Code, e.Message)
	}
	if !strings.Contains(e.Message, "http") {
		t.Fatalf("message = %q, want 说清是协议不对", e.Message)
	}
}

// http:// 允许保存（管理端界面给橙色提示但不阻止），内网地址同样允许 ——
// 下游本来就大概率在内网，这是功能不是漏洞。
func TestPutEndpointAllowsPlainHTTPAndPrivateHosts(t *testing.T) {
	for _, u := range []string{"http://10.0.0.5:8080/wx", "http://127.0.0.1:9000/hook"} {
		r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
		e := decode(t, doAuthed(r, http.MethodPut, endpointPath, `{"url":"`+u+`"}`))
		if e.Code != http.StatusOK {
			t.Fatalf("%s: code = %d, want 200, message = %s", u, e.Code, e.Message)
		}
	}
}

// GET 恒出掩码，绝不出明文。
func TestGetEndpointReturnsMaskedSecretOnly(t *testing.T) {
	eps := &fakeEndpoints{ep: &dispatch.Endpoint{
		AuthorizerAppID: "wx1234567890abcdef",
		URL:             "https://downstream.example/wx",
		Secret:          dispatch.MaskSecret(testEndpointSecret),
		Enabled:         true,
	}}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, endpoints: eps})

	w := doAuthed(r, http.MethodGet, endpointPath, "")
	e := decode(t, w)
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}
	if strings.Contains(w.Body.String(), testEndpointSecret) {
		t.Fatalf("GET 的响应体里出现了明文密钥: %s", w.Body.String())
	}
	d := decodeEndpoint(t, e.Data)
	if d.Secret != "" {
		t.Fatalf("GET 带了 secret 字段 = %q, want 空", d.Secret)
	}
	if !strings.Contains(d.SecretMasked, "••••••••") {
		t.Fatalf("secret_masked = %q, want 掩码形态", d.SecretMasked)
	}
}

// 重置密钥：明文返回一次，且掩码一起给（界面上那一格要跟着变）。
func TestRotateEndpointSecretReturnsPlaintextOnce(t *testing.T) {
	eps := &fakeEndpoints{ep: &dispatch.Endpoint{
		AuthorizerAppID: "wx1234567890abcdef",
		URL:             "https://downstream.example/wx",
		Enabled:         true,
	}}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, endpoints: eps})

	e := decode(t, doAuthed(r, http.MethodPost, endpointSecretPath, ""))
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}
	d := decodeEndpoint(t, e.Data)
	if d.Secret != testEndpointSecret {
		t.Fatalf("secret = %q, want 明文", d.Secret)
	}
	if d.SecretMasked != dispatch.MaskSecret(testEndpointSecret) {
		t.Fatalf("secret_masked = %q, want %q", d.SecretMasked, dispatch.MaskSecret(testEndpointSecret))
	}
	if eps.rotateCalls != 1 {
		t.Fatalf("RotateSecret 调用 = %d 次, want 1", eps.rotateCalls)
	}
}

// 没配过就重置 / 删除 → 404，不是「静默成功」。
func TestRotateAndDeleteReturn404WhenUnconfigured(t *testing.T) {
	tests := map[string]struct{ method, path string }{
		"重置密钥": {http.MethodPost, endpointSecretPath},
		"删除配置": {http.MethodDelete, endpointPath},
	}
	for name, tc := range tests {
		r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})
		e := decode(t, doAuthed(r, tc.method, tc.path, ""))
		if e.Code != http.StatusNotFound {
			t.Errorf("%s: code = %d, want 404, message = %s", name, e.Code, e.Message)
		}
	}
}

func TestDeleteEndpoint(t *testing.T) {
	eps := &fakeEndpoints{ep: &dispatch.Endpoint{
		AuthorizerAppID: "wx1234567890abcdef",
		URL:             "https://downstream.example/wx",
		Enabled:         true,
	}}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, endpoints: eps})

	if e := decode(t, doAuthed(r, http.MethodDelete, endpointPath, "")); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}
	if eps.ep != nil {
		t.Fatal("配置还在, want 已删除")
	}
}

// 四个端点都在既有的「就绪门 → 会话门」之后，不新增门：
// 无会话 401、未初始化 403。
func TestEndpointRequiresSessionAndInitialized(t *testing.T) {
	type call struct{ method, path string }
	calls := []call{
		{http.MethodGet, endpointPath},
		{http.MethodPut, endpointPath},
		{http.MethodPost, endpointSecretPath},
		{http.MethodDelete, endpointPath},
	}

	for _, c := range calls {
		// 已初始化但未登录 → 401
		r := newTestRouter(t, testEnv{initialized: true})
		e := decode(t, doAnon(r, c.method, c.path, ""))
		if e.Code != http.StatusUnauthorized {
			t.Errorf("%s %s 未登录: code = %d, want 401", c.method, c.path, e.Code)
		}

		// 未初始化 → 403（前端唯一能据以跳 /setup 的信号）
		r = newTestRouter(t, testEnv{loggedIn: true})
		e = decode(t, doAuthed(r, c.method, c.path, ""))
		if e.Code != http.StatusForbidden {
			t.Errorf("%s %s 未初始化: code = %d, want 403", c.method, c.path, e.Code)
		}
	}
}

// appid 校验与其它端点同一套。不合法直接 400，绝不带进 SQL 或缓存键。
func TestEndpointRejectsBadAppID(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true})

	bad := "/api/admin/v1/authorizers/wx$bad!/endpoint"
	if e := decode(t, doAuthed(r, http.MethodGet, bad, "")); e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400, message = %s", e.Code, e.Message)
	}
}

func TestTenantPutEndpointRejectsLocalDestination(t *testing.T) {
	eps := &fakeEndpoints{}
	tenant := adminapi.New(adminapi.Deps{Registry: &fakeRegistry{endpoints: eps}, Logger: slog.Default()}).TenantAuthorizers()
	r := gin.New()
	for _, route := range tenant.Routes("member", func(*gin.Context) int64 { return 1 }) {
		if route.Method == "PUT" && route.Path == "/endpoint" {
			r.PUT("/authorizers/:appid/endpoint", route.Handler)
		}
	}
	res := decode(t, doAuthed(r, http.MethodPut, "/authorizers/wx/endpoint", `{"url":"http://127.0.0.1/notify","allow_private":true}`))
	if res.Code != 400 {
		t.Fatalf("tenant endpoint code = %d, want 400", res.Code)
	}
	platform := newTestRouter(t, testEnv{initialized: true, loggedIn: true, endpoints: eps})
	res = decode(t, doAuthed(platform, http.MethodPut, endpointPath, `{"url":"http://127.0.0.1/notify"}`))
	if res.Code != 200 {
		t.Fatalf("platform endpoint code = %d, want 200", res.Code)
	}
	if eps.allowPrivateCalls != 0 {
		t.Fatal("private override used without platform intent")
	}
	res = decode(t, doAuthed(platform, http.MethodPut, endpointPath, `{"url":"http://127.0.0.1/notify","allow_private":true}`))
	if res.Code != 200 || eps.allowPrivateCalls != 1 {
		t.Fatalf("explicit platform override: %+v, calls=%d", res, eps.allowPrivateCalls)
	}
}
