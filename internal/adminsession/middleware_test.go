package adminsession_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

type aliceReader struct{}

func (aliceReader) GetByID(context.Context, int64) (*adminuser.User, error) {
	return nil, adminuser.ErrNotFound
}
func (aliceReader) GetByUsername(_ context.Context, username string) (*adminuser.User, error) {
	if username == "alice" {
		return &adminuser.User{ID: 1, Status: 1, Username: username}, nil
	}
	return nil, adminuser.ErrNotFound
}

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

// errorEnvelope 对应 httpx.ErrorL 写出的标准错误信封，这里只关心 code 字段。
type errorEnvelope struct {
	Code int `json:"code"`
}

// newRequireRouter 装配一条挂了 Require 中间件的路由：下游 handler 把「自己是否
// 被执行」写进 downstreamCalled，并在 gotSubject 非 nil 时记录 Subject(c) 的值。
// 这是本文件所有用例的核心断言载体——只看状态码测不出「Abort 被删掉」这种回归。
func newRequireRouter(store *adminsession.Store, downstreamCalled *bool, gotSubject *string) *gin.Engine {
	r := gin.New()
	r.Use(adminsession.Require(store, aliceReader{}))
	r.GET("/protected", func(c *gin.Context) {
		*downstreamCalled = true
		if gotSubject != nil {
			*gotSubject = adminsession.Subject(c)
		}
		c.Status(http.StatusOK)
	})
	return r
}

func decodeErrorEnvelope(t *testing.T, body []byte) errorEnvelope {
	t.Helper()
	var env errorEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("解析响应体失败: %v, body=%s", err, body)
	}
	return env
}

// TestRequireNoCookieBlocksDownstream 是核心回归测试：无 Cookie 时 Require 必须
// c.Abort()，下游 handler 绝不能被执行到。若某天有人删掉 middleware.go 里对应的
// Abort() 调用，gin 的迭代式处理链仍会往下走到 /protected，本用例就会 FAIL。
func TestRequireNoCookieBlocksDownstream(t *testing.T) {
	store := newStore(t, time.Minute)
	var called bool
	r := newRequireRouter(store, &called, nil)

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if called {
		t.Fatal("无 Cookie 时下游 handler 被执行了，Require 未能 Abort")
	}

	env := decodeErrorEnvelope(t, w.Body.Bytes())
	if env.Code != http.StatusUnauthorized {
		t.Errorf("code = %d, want %d", env.Code, http.StatusUnauthorized)
	}
}

// TestRequireDestroyedSessionBlocksDownstream 覆盖「Cookie 存在但会话解析不出来」
// 这条失败路径——用一个已 Destroy 的会话 ID，同样要求下游 handler 不被执行。
func TestRequireDestroyedSessionBlocksDownstream(t *testing.T) {
	store := newStore(t, time.Minute)
	ctx := context.Background()
	id, err := store.Create(ctx, "alice")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := store.Destroy(ctx, id); err != nil {
		t.Fatalf("Destroy() error = %v", err)
	}

	var called bool
	r := newRequireRouter(store, &called, nil)

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.AddCookie(&http.Cookie{Name: adminsession.CookieAdmin, Value: id})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if called {
		t.Fatal("会话已失效时下游 handler 被执行了，Require 未能 Abort")
	}

	env := decodeErrorEnvelope(t, w.Body.Bytes())
	if env.Code != http.StatusUnauthorized {
		t.Errorf("code = %d, want %d", env.Code, http.StatusUnauthorized)
	}
}

// TestRequireValidSessionCallsDownstream 是通过路径：有效 Cookie 必须放行到下游
// handler，且 handler 内部 adminsession.Subject(c) 能取到 Create 时写入的 subject。
func TestRequireValidSessionCallsDownstream(t *testing.T) {
	store := newStore(t, time.Minute)
	ctx := context.Background()
	id, err := store.Create(ctx, "alice")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	var called bool
	var subject string
	r := newRequireRouter(store, &called, &subject)

	req := httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.AddCookie(&http.Cookie{Name: adminsession.CookieAdmin, Value: id})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if !called {
		t.Fatal("有效 Cookie 时下游 handler 未被执行")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d, want %d", w.Code, http.StatusOK)
	}
	if subject != "alice" {
		t.Errorf("Subject(c) = %q, want %q", subject, "alice")
	}
}

// TestSubjectOnBareContextReturnsEmpty 确认 Subject 在未经过 Require 的裸
// gin.Context 上（ContextKey 从未写入）返回空串，而不是 panic 或脏值。
func TestSubjectOnBareContextReturnsEmpty(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if got := adminsession.Subject(c); got != "" {
		t.Fatalf("Subject() = %q, want empty string", got)
	}
}

type renewalCounter struct {
	cache.Cache
	reads int
}

func (m *renewalCounter) GetIndexed(ctx context.Context, key, index string, ttl time.Duration) (string, bool, error) {
	m.reads++
	return m.Cache.GetIndexed(ctx, key, index, ttl)
}

func TestRequireWithoutRenewalStillValidatesAdmin(t *testing.T) {
	ctx := context.Background()
	mc := &renewalCounter{Cache: cache.NewLocal()}
	store := adminsession.NewStore(mc, "check:", time.Minute)
	id, err := store.Create(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.GET("/status", adminsession.RequireWithoutRenewal(store, aliceReader{}), func(c *gin.Context) {
		c.String(http.StatusOK, adminsession.Subject(c))
	})
	req := httptest.NewRequest(http.MethodGet, "/status", nil)
	req.AddCookie(&http.Cookie{Name: adminsession.CookieAdmin, Value: id})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Body.String() != "alice" || mc.reads != 0 {
		t.Fatalf("subject = %q, renewing reads = %d", w.Body.String(), mc.reads)
	}
}
