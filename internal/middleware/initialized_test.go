package middleware_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/middleware"
)

// fakeChecker 是 InitializedChecker 的桩：Ready 的返回值由用例指定，
// 并记录调用次数，用来钉死「门走的是 Ready 而不是 Initialized」。
type fakeChecker struct {
	initialized bool
	readyErr    error
	readyCalls  int
}

func (f *fakeChecker) Initialized() bool { return f.initialized }

func (f *fakeChecker) Ready(context.Context) error {
	f.readyCalls++
	return f.readyErr
}

// newGatedEngine 挂上就绪门与一个会标记自己被执行过的下游 handler。
// 日志写进返回的 buffer，供断言「服务端故障必须留下线索」。
func newGatedEngine(chk middleware.InitializedChecker, reached *bool) (*gin.Engine, *strings.Builder) {
	var logs strings.Builder
	r := gin.New()
	g := r.Group("/inner")
	g.Use(middleware.RequireInitialized(chk, slog.New(slog.NewTextHandler(&logs, nil))))
	g.GET("/ping", func(c *gin.Context) {
		*reached = true
		httpx.InnerOK(c, gin.H{"pong": true})
	})
	return r, &logs
}

// 未初始化时 /inner 统一短路成 1005，且下游 handler 不得被执行。
// HTTP 状态仍是 200：/inner 的兼容契约要求真实码进信封。
func TestRequireInitializedShortCircuitsWith1005(t *testing.T) {
	chk := &fakeChecker{readyErr: bootstrap.ErrNotInitialized}
	reached := false
	r, _ := newGatedEngine(chk, &reached)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/ping", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	want := `{"code":1005,"msg":"系统尚未初始化","data":null}`
	if got := w.Body.String(); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
	if reached {
		t.Error("未初始化时下游 handler 仍被执行了")
	}
}

// 门必须调 Ready（会读库自愈）而不是 Initialized：
// 这里让 Initialized() 报 false、Ready() 报成功，请求应当照常放行——
// 别的实例完成 setup 后，本实例无需重启就能恢复服务。
func TestRequireInitializedUsesReadyNotInitialized(t *testing.T) {
	chk := &fakeChecker{initialized: false, readyErr: nil}
	reached := false
	r, _ := newGatedEngine(chk, &reached)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/ping", nil))

	if !reached {
		t.Fatal("Ready 成功时下游 handler 应被执行")
	}
	if chk.readyCalls != 1 {
		t.Errorf("Ready 调用次数 = %d, want 1", chk.readyCalls)
	}
	want := `{"code":0,"msg":"","data":{"pong":true}}`
	if got := w.Body.String(); got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

// 就绪门必须区分「未初始化」与「服务端故障」。
//
// Ready → Components 除了 ErrNotInitialized，还会返回读库失败、或主密钥解不开
// 密文导致的装配失败。旧实现把这些也回成 1005「系统尚未初始化」且不记日志：
// 多实例里某台 CONFIG_ENCRYPTION_KEY 配错，它对 Java 侧永远回「未初始化」而
// 服务端零线索——运维查 system_config 发现是好的，病根查不出来。
// 修复后非哨兵一律 1003，且必须在服务端留下带真实 err 的日志。
func TestRequireInitializedDistinguishesServerFailure(t *testing.T) {
	realErr := errors.New("解密 app_secret 失败：主密钥不匹配")
	chk := &fakeChecker{readyErr: realErr}
	reached := false
	r, logs := newGatedEngine(chk, &reached)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/inner/ping", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	body := w.Body.String()
	if strings.Contains(body, `"code":1005`) {
		t.Fatalf("body = %s —— 服务端故障被说成了 1005「系统尚未初始化」", body)
	}
	if !strings.Contains(body, `"code":1003`) {
		t.Fatalf("body = %s, want code 1003", body)
	}
	if reached {
		t.Error("就绪检查失败时下游 handler 仍被执行了")
	}
	if !strings.Contains(logs.String(), realErr.Error()) {
		t.Errorf("服务端日志里没有真实 err，日志内容:\n%s", logs.String())
	}
}
