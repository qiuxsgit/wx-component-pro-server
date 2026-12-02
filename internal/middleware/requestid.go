// Package middleware 提供全局 HTTP 中间件。
// 注册顺序固定为 RequestID → Recovery → AccessLog。
package middleware

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// HeaderRequestID 是链路追踪头，存在则透传，不存在则生成。
const HeaderRequestID = "X-Request-ID"

// RequestID 注入/透传请求 ID，写进 gin.Context 与响应头。
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		rid := c.GetHeader(HeaderRequestID)
		if rid == "" {
			rid = newRequestID()
		}
		c.Set(httpx.RequestIDKey, rid)
		c.Header(HeaderRequestID, rid)
		c.Next()
	}
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 失败属于不可恢复的环境问题，但请求 ID 只用于排障，
		// 退化成空串比让请求失败更合适。
		return ""
	}
	return hex.EncodeToString(b[:])
}
