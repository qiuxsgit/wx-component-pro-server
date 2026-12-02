package tokenaudit_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
)

// captureRecorder 同步记下所有记录，中间件测试不需要异步管道。
type captureRecorder struct{ got []tokenaudit.Record }

func (c *captureRecorder) Record(r tokenaudit.Record) { c.got = append(c.got, r) }

func init() { gin.SetMode(gin.TestMode) }

// runMiddleware 挂上审计中间件跑一次请求，返回采集到的唯一一条记录。
func runMiddleware(t *testing.T, cfg tokenaudit.MiddlewareConfig, req *http.Request, h gin.HandlerFunc) tokenaudit.Record {
	t.Helper()
	capt := &captureRecorder{}
	r := gin.New()
	r.GET("/t", tokenaudit.Middleware(capt, cfg), h)
	r.ServeHTTP(httptest.NewRecorder(), req)

	if len(capt.got) != 1 {
		t.Fatalf("应恰好采集 1 条记录，实际 %d 条", len(capt.got))
	}
	return capt.got[0]
}

func authorizerCfg() tokenaudit.MiddlewareConfig {
	return tokenaudit.MiddlewareConfig{
		TokenKind:   tokenaudit.TokenAuthorizer,
		TargetAppID: tokenaudit.QueryAppID,
	}
}

// 成功请求应记 result_code=0，且 fail_reason 为空。
func TestMiddlewareRecordsSuccess(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/t?appid=wxabc", nil)
	req.Header.Set(tokenaudit.CallerHeader, "order-service")

	got := runMiddleware(t, authorizerCfg(), req, func(c *gin.Context) {
		httpx.InnerOK(c, gin.H{"token": "secret"})
	})

	if got.ResultCode != httpx.InnerCodeOK {
		t.Fatalf("result_code 应为 0，实际 %d", got.ResultCode)
	}
	if got.FailReason != "" {
		t.Fatalf("成功时 fail_reason 应为空，实际 %q", got.FailReason)
	}
	if got.Caller != "order-service" {
		t.Fatalf("caller 应取自 X-Caller，实际 %q", got.Caller)
	}
	if got.TargetAppID != "wxabc" {
		t.Fatalf("target_appid 应取自 query，实际 %q", got.TargetAppID)
	}
	if got.TokenKind != tokenaudit.TokenAuthorizer {
		t.Fatalf("token_kind 应为授权方，实际 %d", got.TokenKind)
	}
	if got.Action != tokenaudit.ActionIssue {
		t.Fatalf("action 应为取用，实际 %d", got.Action)
	}
	if got.CallerKind != tokenaudit.CallerDownstream {
		t.Fatalf("caller_kind 应为下游，实际 %d", got.CallerKind)
	}
}

// 四种 /inner 失败码都要如实落到 result_code，并带上信封 msg 作为 fail_reason。
func TestMiddlewareRecordsEachFailureCode(t *testing.T) {
	cases := []struct {
		name string
		code int
		msg  string
	}{
		{"ticket 未就绪", httpx.InnerCodeTicketNotReady, "component_verify_ticket 尚未就绪"},
		{"需重新授权", httpx.InnerCodeAuthorizerNotFound, "授权方不存在或需重新授权"},
		{"微信接口失败", httpx.InnerCodeWechatAPIFailed, "获取 authorizer_access_token 失败"},
		{"参数错误", httpx.InnerCodeBadRequest, "appid 格式不合法"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/t?appid=wxabc", nil)
			got := runMiddleware(t, authorizerCfg(), req, func(c *gin.Context) {
				httpx.InnerFail(c, tc.code, tc.msg)
			})

			if got.ResultCode != tc.code {
				t.Fatalf("result_code 应为 %d，实际 %d", tc.code, got.ResultCode)
			}
			if got.FailReason != tc.msg {
				t.Fatalf("fail_reason 应为 %q，实际 %q", tc.msg, got.FailReason)
			}
		})
	}
}

// 没带 X-Caller 的下游要记成 unknown，而不是空串——空串在列表里看不出是「没带」还是「丢了」。
func TestMiddlewareFallsBackToUnknownCaller(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/t?appid=wxabc", nil)
	req.Header.Set("User-Agent", "okhttp/4.12.0")

	got := runMiddleware(t, authorizerCfg(), req, func(c *gin.Context) {
		httpx.InnerOK(c, nil)
	})

	if got.Caller != tokenaudit.CallerUnknown {
		t.Fatalf("缺 X-Caller 应记 unknown，实际 %q", got.Caller)
	}
	if got.UserAgent != "okhttp/4.12.0" {
		t.Fatalf("应留下 User-Agent 作为辅助线索，实际 %q", got.UserAgent)
	}
	if got.ClientIP == "" {
		t.Fatal("应留下来源 IP 作为辅助线索，实际为空")
	}
}

// X-Caller 完全由调用方控制，必须洗掉换行等能伪造日志行的字符。
func TestMiddlewareSanitizesCallerHeader(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"换行注入", "evil\ncaller=admin", "evilcalleradmin"},
		{"回车与制表", "a\r\tb", "ab"},
		{"保留常规服务名字符", "order-service.v2_1", "order-service.v2_1"},
		{"全是非法字符则回 unknown", "中文///", tokenaudit.CallerUnknown},
		{"超长截断到列宽", strings.Repeat("a", 200), strings.Repeat("a", 64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/t?appid=wxabc", nil)
			req.Header.Set(tokenaudit.CallerHeader, tc.raw)

			got := runMiddleware(t, authorizerCfg(), req, func(c *gin.Context) {
				httpx.InnerOK(c, nil)
			})

			if got.Caller != tc.want {
				t.Fatalf("caller 应被洗成 %q，实际 %q", tc.want, got.Caller)
			}
		})
	}
}

// 服务商令牌口没有 appid 参数，target_appid 取服务商自身 appid。
func TestMiddlewareUsesStaticAppIDForComponentToken(t *testing.T) {
	cfg := tokenaudit.MiddlewareConfig{
		TokenKind:   tokenaudit.TokenComponent,
		TargetAppID: tokenaudit.StaticAppID(func() string { return "wxcomponent" }),
	}
	req := httptest.NewRequest(http.MethodGet, "/t", nil)

	got := runMiddleware(t, cfg, req, func(c *gin.Context) {
		httpx.InnerOK(c, nil)
	})

	if got.TargetAppID != "wxcomponent" {
		t.Fatalf("target_appid 应为服务商自身 appid，实际 %q", got.TargetAppID)
	}
	if got.TokenKind != tokenaudit.TokenComponent {
		t.Fatalf("token_kind 应为服务商，实际 %d", got.TokenKind)
	}
}

// 未初始化时服务商 appid 还取不到，StaticAppID 不能因此 panic。
func TestStaticAppIDToleratesNilAndEmpty(t *testing.T) {
	cfg := tokenaudit.MiddlewareConfig{
		TokenKind:   tokenaudit.TokenComponent,
		TargetAppID: tokenaudit.StaticAppID(nil),
	}
	req := httptest.NewRequest(http.MethodGet, "/t", nil)

	got := runMiddleware(t, cfg, req, func(c *gin.Context) {
		httpx.InnerOK(c, nil)
	})

	if got.TargetAppID != "" {
		t.Fatalf("取不到服务商 appid 时应留空，实际 %q", got.TargetAppID)
	}
}

// handler panic 时记录仍要落下——这正是把 Record 放进 defer 的理由。
func TestMiddlewareRecordsOnPanic(t *testing.T) {
	capt := &captureRecorder{}
	r := gin.New()
	r.Use(gin.Recovery())
	r.GET("/t", tokenaudit.Middleware(capt, authorizerCfg()), func(c *gin.Context) {
		panic("boom")
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/t?appid=wxabc", nil))

	if len(capt.got) != 1 {
		t.Fatalf("panic 路径也应留下 1 条记录，实际 %d 条", len(capt.got))
	}
	if capt.got[0].ResultCode != tokenaudit.ResultCodeUnknown {
		t.Fatalf("panic 时 result_code 应为哨兵值 %d（记 0 会谎报成功），实际 %d",
			tokenaudit.ResultCodeUnknown, capt.got[0].ResultCode)
	}
}

// request_id 要能与访问日志对上。
func TestMiddlewareCarriesRequestID(t *testing.T) {
	capt := &captureRecorder{}
	r := gin.New()
	r.GET("/t", func(c *gin.Context) {
		c.Set(httpx.RequestIDKey, "req-123")
		c.Next()
	}, tokenaudit.Middleware(capt, authorizerCfg()), func(c *gin.Context) {
		httpx.InnerOK(c, nil)
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/t?appid=wxabc", nil))

	if len(capt.got) != 1 || capt.got[0].RequestID != "req-123" {
		t.Fatalf("应带上 request_id = req-123，实际 %+v", capt.got)
	}
}
