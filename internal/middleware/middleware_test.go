package middleware_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/middleware"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestRequestIDPassesThroughIncomingHeader(t *testing.T) {
	r := gin.New()
	r.Use(middleware.RequestID())

	var seen string
	r.GET("/", func(c *gin.Context) {
		seen = httpx.RequestID(c)
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(middleware.HeaderRequestID, "rid-from-caller")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if seen != "rid-from-caller" {
		t.Fatalf("context request id = %q, want %q", seen, "rid-from-caller")
	}
	if got := w.Header().Get(middleware.HeaderRequestID); got != "rid-from-caller" {
		t.Fatalf("response header = %q, want %q", got, "rid-from-caller")
	}
}

func TestRequestIDGeneratesWhenAbsent(t *testing.T) {
	r := gin.New()
	r.Use(middleware.RequestID())
	r.GET("/", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))

	if got := w.Header().Get(middleware.HeaderRequestID); got == "" {
		t.Fatal("未注入 request id")
	}
}

func TestRecoveryTurnsPanicIntoEnvelope(t *testing.T) {
	r := gin.New()
	r.Use(middleware.RequestID(), middleware.Recovery(discardLogger()))
	r.GET("/boom", func(*gin.Context) { panic("boom") })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/boom", nil))

	// panic 也要落成标准信封，HTTP 状态仍为 200。
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	if body := w.Body.String(); body == "" || body[:12] != `{"code":500,` {
		t.Fatalf("body = %s, want 500 信封", body)
	}
}

// TestAccessLogWritesEvenOnPanic 是回归测试：AccessLog 之前把 logger.Info 写在
// c.Next() 之后的普通语句位置（没放进 defer）。中间件顺序是
// RequestID → Recovery → AccessLog，panic 展开会先经过 AccessLog 的栈帧、
// 跳过那条 Info 语句，才到达 Recovery 的 defer recover() —— 导致每个 panic
// 请求都不会产生 access 日志行。这里把三个中间件按真实顺序全挂上，
// 断言 panic 路径下 access 与 panic recovered 两条日志都必须写出来。
func TestAccessLogWritesEvenOnPanic(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	r := gin.New()
	r.Use(middleware.RequestID(), middleware.Recovery(logger), middleware.AccessLog(logger))
	r.GET("/boom", func(*gin.Context) { panic("boom") })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/boom", nil))

	// Recovery 仍正常工作：HTTP 状态 200，响应体是 500 信封。
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}
	if body := w.Body.String(); body == "" || body[:12] != `{"code":500,` {
		t.Fatalf("body = %s, want 500 信封", body)
	}

	// access 日志行必须存在——panic 也不例外。
	logs := buf.String()
	if !strings.Contains(logs, `"msg":"access"`) {
		t.Fatalf("日志中缺少 access 记录，got: %s", logs)
	}
	if !strings.Contains(logs, `"msg":"panic recovered"`) {
		t.Fatalf("日志中缺少 panic recovered 记录，got: %s", logs)
	}
}

// TestAccessLogWritesOnSuccess 确认非 panic 路径下 access 日志字段齐全、行为不变。
func TestAccessLogWritesOnSuccess(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))

	r := gin.New()
	r.Use(middleware.RequestID(), middleware.Recovery(logger), middleware.AccessLog(logger))
	r.GET("/ok", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ok", nil))

	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want 200", w.Code)
	}

	logs := buf.String()
	if !strings.Contains(logs, `"msg":"access"`) {
		t.Fatalf("日志中缺少 access 记录，got: %s", logs)
	}
	if strings.Contains(logs, `"msg":"panic recovered"`) {
		t.Fatalf("非 panic 路径不应出现 panic recovered 记录，got: %s", logs)
	}
}
