// Package adminsession 管理管理端会话。
//
// 会话存缓存（生产为 Redis）而非 JWT：管理端与前端同源部署，Cookie 是更简单也
// 更安全的载体——HttpOnly 的 Cookie 读不到，而 localStorage 里的 JWT 一旦 XSS 就全丢。
// 服务端存储还换来一个 JWT 给不了的能力：登出即刻失效。
package adminsession

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

// Cookie 名与存活时间。
const (
	CookieAdmin = "wxcp_admin_session"
	CookieSetup = "wxcp_setup_session"

	TTLAdmin = 7 * 24 * time.Hour
	TTLSetup = 15 * time.Minute
)

// ContextKey 是中间件写进 gin.Context 的键名，值为会话主体（管理员用户名）。
const ContextKey = "admin_subject"

// sessionIDBytes 是会话 ID 的随机字节数，hex 编码后 64 字符。
const sessionIDBytes = 32

// ErrNoSession 表示会话不存在或已过期。
var ErrNoSession = errors.New("adminsession: 会话不存在或已过期")

// Store 读写某一类会话。prefix 隔离不同类别 —— setup 会话与管理员会话
// 共用缓存但绝不能互相解析。
type Store struct {
	mc     cache.Cache
	prefix string
	ttl    time.Duration
}

// NewStore 构造会话存储。
func NewStore(mc cache.Cache, prefix string, ttl time.Duration) *Store {
	return &Store{mc: mc, prefix: prefix, ttl: ttl}
}

func (s *Store) key(id string) string { return s.prefix + id }

// Create 新建会话，返回会话 ID。
func (s *Store) Create(ctx context.Context, subject string) (string, error) {
	id, err := randomID()
	if err != nil {
		return "", err
	}

	if err := s.mc.Set(ctx, s.key(id), subject, s.ttl); err != nil {
		return "", fmt.Errorf("adminsession.Create: %w", err)
	}
	return id, nil
}

func randomID() (string, error) {
	var buf [sessionIDBytes]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("adminsession.Create 取随机数: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// Resolve 解析会话并滑动续期。不存在返回 ErrNoSession。
func (s *Store) Resolve(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", ErrNoSession
	}
	subject, ok, err := s.mc.Get(ctx, s.key(id))
	if err != nil {
		return "", fmt.Errorf("adminsession.Resolve: %w", err)
	}
	if !ok {
		return "", ErrNoSession
	}
	// 滑动续期：每次通过鉴权就把存活时间推满，活跃使用者不会用着用着被踢出去。
	// 续期失败不影响本次鉴权，只是这条会话会按原到期时间失效。
	if err := s.mc.Set(ctx, s.key(id), subject, s.ttl); err != nil {
		return subject, nil //nolint:nilerr // 续期失败不该让已通过的鉴权失败
	}
	return subject, nil
}

// Destroy 立即销毁会话。
func (s *Store) Destroy(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	if err := s.mc.Del(ctx, s.key(id)); err != nil {
		return fmt.Errorf("adminsession.Destroy: %w", err)
	}
	return nil
}

// SetCookie 下发会话 Cookie。
//
// HttpOnly 挡住 JS 读取（XSS 也拿不走）；Secure 只走 HTTPS；
// SameSite=Strict 挡住 CSRF —— 管理端全是同源导航，不存在需要跨站带 Cookie 的场景。
func (s *Store) SetCookie(c *gin.Context, name, id string) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     name,
		Value:    id,
		Path:     "/",
		MaxAge:   int(s.ttl.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}

// ClearCookie 让浏览器立即丢弃会话 Cookie。属性必须与 SetCookie 一致，否则浏览器不认。
func (s *Store) ClearCookie(c *gin.Context, name string) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
}
