package usersession

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// CookieName 是租户用户会话的 Cookie 名。
const CookieName = "wxcp_user_session"

// SetCookie 下发会话 Cookie。
func (s *Store) SetCookie(c *gin.Context, id string) {
	setCookie(c, id, int(TTL.Seconds()))
}

// ClearCookie 让浏览器立即丢弃会话 Cookie。
func (s *Store) ClearCookie(c *gin.Context) {
	setCookie(c, "", -1)
}

func setCookie(c *gin.Context, id string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     CookieName,
		Value:    id,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}
