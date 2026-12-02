package middleware

import (
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// AccessLog 每请求记录一条访问日志。
// 不记录请求体：回调体含凭据，且大体积会拖慢日志写入。
func AccessLog(logger *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()

		// 放进 defer 而非 c.Next() 之后的普通语句：中间件顺序是
		// RequestID → Recovery → AccessLog，Recovery 的 recover 在更外层的栈帧，
		// 因此 panic 展开会先跳过本帧的后续语句。不用 defer 就会丢掉每个 panic 请求的访问日志。
		defer func() {
			logger.Info("access",
				"request_id", httpx.RequestID(c),
				"method", c.Request.Method,
				"path", c.Request.URL.Path,
				"status", c.Writer.Status(),
				"latency_ms", time.Since(start).Milliseconds(),
				"client_ip", c.ClientIP(),
			)
		}()

		c.Next()
	}
}
