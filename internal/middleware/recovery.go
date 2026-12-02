package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// Recovery 捕获 panic，落成 500 信封并记录堆栈。
func Recovery(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.Error("panic recovered",
					"request_id", httpx.RequestID(c),
					"path", c.Request.URL.Path,
					"panic", fmt.Sprint(rec),
					"stack", string(debug.Stack()),
				)
				c.Abort()
				// 此处用 ErrorL 而非 Fail 是刻意的：Fail 的价值在于「记录真实 err」，
				// 而上一行已经把 panic 值与完整堆栈记进日志了，再调 Fail 只会重复记一遍。
				// CLAUDE.md「500 必须用 Fail」针对的是 handler 里拿到 error 的场景。
				httpx.ErrorL(c, http.StatusInternalServerError, "服务器内部错误")
			}
		}()
		c.Next()
	}
}
