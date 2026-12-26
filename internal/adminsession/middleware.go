package adminsession

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// Require 返回一个鉴权中间件：无有效会话即 401 并中止。
// 通过时把会话主体写进 gin.Context，供 handler 记操作日志。
func Require(store *Store, users UserReader) gin.HandlerFunc {
	return require(store, users, true)
}

// RequireWithoutRenewal 鉴权但不延长会话，用于自动轮询。
func RequireWithoutRenewal(store *Store, users UserReader) gin.HandlerFunc {
	return require(store, users, false)
}

func require(store *Store, users UserReader, renew bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, err := c.Cookie(CookieAdmin)
		if err != nil {
			httpx.ErrorS(c, httpx.SubNotLoggedIn, "未登录")
			c.Abort()
			return
		}
		user, err := store.resolveAdmin(c.Request.Context(), id, users, renew)
		if err != nil {
			if errors.Is(err, ErrNoSession) {
				httpx.ErrorS(c, httpx.SubNotLoggedIn, "登录已失效，请重新登录")
			} else {
				httpx.Fail(c, http.StatusInternalServerError, "读取管理员账号失败", err)
			}
			c.Abort()
			return
		}
		c.Set(ContextKey, user.Username)
		c.Set("admin_user_id", user.ID)
		c.Set("admin_session_version", user.SessionVersion)
		c.Set("admin_role", string(user.Role))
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

func UserID(c *gin.Context) int64 { return c.GetInt64("admin_user_id") }

func SessionVersion(c *gin.Context) int64 { return c.GetInt64("admin_session_version") }

func Role(c *gin.Context) adminuser.Role { return adminuser.Role(c.GetString("admin_role")) }
