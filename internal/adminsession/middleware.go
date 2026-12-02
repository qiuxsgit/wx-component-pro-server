package adminsession

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// Require 返回一个鉴权中间件：无有效会话即 401 并中止。
// 通过时把会话主体写进 gin.Context，供 handler 记操作日志。
func Require(store *Store, cookieName string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := c.Cookie(cookieName)
		if err != nil {
			httpx.ErrorL(c, http.StatusUnauthorized, "未登录")
			c.Abort()
			return
		}
		subject, err := store.Resolve(c.Request.Context(), id)
		if err != nil {
			httpx.ErrorL(c, http.StatusUnauthorized, "登录已失效，请重新登录")
			c.Abort()
			return
		}
		c.Set(ContextKey, subject)
		c.Next()
	}
}

// Subject 取出当前会话主体，未鉴权时返回空串。
func Subject(c *gin.Context) string {
	if v, ok := c.Get(ContextKey); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}
