package router_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/innerapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/router"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

func testDeps() router.Deps {
	return router.Deps{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// fakeRegistry 顶替 *bootstrap.Registry，实现 router.RuntimeRegistry。
//
// [重要] 它的存在就是 Deps.Registry 收成接口的全部理由：bootstrap.New 建出来的
// 仓储持有 *sql.DB，测试里一调就 panic，于是装配接线（就绪门挂没挂上、/wx 两条
// 路由注册没注册、resolver 是不是 Registry.Pipeline）此前一条用例都没有。
type fakeRegistry struct {
	ready         error
	pipelineCalls atomic.Int32
}

func (f *fakeRegistry) Initialized() bool { return f.ready == nil }

func (f *fakeRegistry) Ready(context.Context) error { return f.ready }

// Pipeline 恒返 nil：未初始化时真实实现也返回 nil，/wx 的 handler 据此降级。
// 计数是为了证明 resolver 真的接到了本对象上，而不是某个恒返 nil 的闭包。
func (f *fakeRegistry) Pipeline() *callback.Pipeline {
	f.pipelineCalls.Add(1)
	return nil
}

// fakeComponentToken 让 /inner/component-access-token 在门放行时能正常返回。
//
// 若不注入而留 nil，就绪门被拆掉后 handler 会 panic，测试是"因为崩了"而红的；
// 注入之后它会干干净净地回 code:0，红的原因才是"门没拦住"。
type fakeComponentToken struct{}

func (fakeComponentToken) Token(context.Context) (string, error) { return "fake-token", nil }

// newInnerAPI 造一个只接了服务商令牌的 /inner API，其余依赖用不到。
func newInnerAPI() *innerapi.API {
	return innerapi.New(innerapi.Deps{
		ComponentToken: fakeComponentToken{},
		ComponentAppID: func() string { return "wxcomponent00000" },
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func TestHealthReturnsRealStatusCode(t *testing.T) {
	r := router.New(testDeps())

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	if got := w.Body.String(); got != `{"status":"ok"}` {
		t.Fatalf("body = %q, want %q", got, `{"status":"ok"}`)
	}
}

// 就绪门必须真的挂在 /inner 组上。
//
// 这条以前没有任何用例覆盖：router_test 只能传全 nil 依赖验 /health，
// 「middleware.RequireInitialized 那一行被删掉」不会让任何测试变红。
func TestInnerGroupIsGatedByReadiness(t *testing.T) {
	reg := &fakeRegistry{ready: bootstrap.ErrNotInitialized}
	d := testDeps()
	d.Registry = reg
	d.Inner = newInnerAPI()
	r := router.New(d)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/component-access-token", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200（/inner 真实码进信封）", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":1005`) {
		t.Fatalf("body = %s, want code 1005 —— 就绪门没有挂在 /inner 上", body)
	}
}

// 就绪门放行后 /inner 照常工作 —— 证明上一条的 1005 来自门而不是来自坏掉的接线。
func TestInnerGroupPassesWhenReady(t *testing.T) {
	d := testDeps()
	d.Registry = &fakeRegistry{ready: nil}
	d.Inner = newInnerAPI()
	r := router.New(d)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/component-access-token", nil))

	if body := w.Body.String(); !strings.Contains(body, `"code":0`) {
		t.Fatalf("body = %s, want code 0", body)
	}
}

// /wx 的两条回调路由都必须注册，且未初始化（Pipeline() 为 nil）时都回明文 success。
//
// 回非 success 会让微信持续重推；少注册一条则那个入口静默 404，
// 同样表现为"微信一直重推"，但排查方向完全不同。
func TestWxCallbackRoutesBothRegisteredAndAlwaysSuccess(t *testing.T) {
	reg := &fakeRegistry{ready: bootstrap.ErrNotInitialized}
	d := testDeps()
	d.Registry = reg
	r := router.New(d)

	paths := []string{
		"/wx/isv/callback",
		"/wx/isv/app/wx1234567890abcdef/callback",
	}
	for _, p := range paths {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, p, strings.NewReader("")))

		if w.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200（路由未注册？）", p, w.Code)
			continue
		}
		if got := w.Body.String(); got != "success" {
			t.Errorf("%s: body = %q, want 明文 success", p, got)
		}
	}

	// resolver 必须是 Registry.Pipeline 本身：两条路由各解析一次。
	// 若接线成了别的闭包（比如恒 nil），计数会停在 0 而 body 依然是 success ——
	// 只断言 success 的话这条错误接线是看不出来的。
	if n := reg.pipelineCalls.Load(); n != int32(len(paths)) {
		t.Errorf("Pipeline() 调用次数 = %d, want %d —— resolver 没有接到 Registry.Pipeline 上",
			n, len(paths))
	}
}

// Registry 为空时 /wx 不注册（单测只验 /health 的用法要继续成立）。
func TestWxRoutesAbsentWithoutRegistry(t *testing.T) {
	r := router.New(testDeps())

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/wx/isv/callback", nil))

	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
}

// Admin 为空时 /api/admin/v1 整组不注册。
func TestAdminGroupAbsentWithoutAdmin(t *testing.T) {
	d := testDeps()
	d.Registry = &fakeRegistry{ready: nil}
	r := router.New(d)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/v1/setup/status", nil))

	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", w.Code)
	}
}
