package adminsession_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func newStore(t *testing.T, ttl time.Duration) *adminsession.Store {
	t.Helper()
	return adminsession.NewStore(cache.NewLocal(), "wxcp:test:sess:", ttl)
}

func TestCreateResolveDestroy(t *testing.T) {
	st := newStore(t, time.Minute)
	ctx := context.Background()

	id, err := st.Create(ctx, "admin")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if len(id) != 64 {
		t.Errorf("会话 ID 长度 = %d, want 64", len(id))
	}

	subject, err := st.Resolve(ctx, id)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if subject != "admin" {
		t.Errorf("subject = %q, want %q", subject, "admin")
	}

	if err := st.Destroy(ctx, id); err != nil {
		t.Fatalf("Destroy() error = %v", err)
	}
	if _, err := st.Resolve(ctx, id); !errors.Is(err, adminsession.ErrNoSession) {
		t.Fatalf("销毁后 err = %v, want ErrNoSession", err)
	}
}

func TestResolveUnknownSession(t *testing.T) {
	st := newStore(t, time.Minute)

	for name, id := range map[string]string{
		"空":   "",
		"不存在": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
	} {
		if _, err := st.Resolve(context.Background(), id); !errors.Is(err, adminsession.ErrNoSession) {
			t.Errorf("%s: err = %v, want ErrNoSession", name, err)
		}
	}
}

// 两次 Create 必须给出不同 ID。
func TestCreateGivesUniqueIDs(t *testing.T) {
	st := newStore(t, time.Minute)
	ctx := context.Background()

	a, _ := st.Create(ctx, "admin")
	b, _ := st.Create(ctx, "admin")
	if a == b {
		t.Fatal("两次 Create 返回了相同的会话 ID")
	}
}

// 两个前缀不同的 Store 互不可见 —— setup 会话不能拿来当管理员会话用。
func TestPrefixesAreIsolated(t *testing.T) {
	mc := cache.NewLocal()
	setupStore := adminsession.NewStore(mc, "wxcp:test:setup:", time.Minute)
	adminStore := adminsession.NewStore(mc, "wxcp:test:admin:", time.Minute)
	ctx := context.Background()

	id, _ := setupStore.Create(ctx, "setup")
	if _, err := adminStore.Resolve(ctx, id); !errors.Is(err, adminsession.ErrNoSession) {
		t.Fatalf("setup 会话被 admin Store 解析成功，err = %v", err)
	}
}
