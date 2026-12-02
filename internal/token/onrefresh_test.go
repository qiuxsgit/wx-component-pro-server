package token_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/token"
)

// refreshCall 是 OnRefresh 一次触发的入参快照。
type refreshCall struct {
	expiresAt time.Time
	err       error
}

// refreshSpy 记录 OnRefresh 的每次触发。
type refreshSpy struct {
	mu    sync.Mutex
	calls []refreshCall
}

func (s *refreshSpy) hook() func(time.Time, error) {
	return func(exp time.Time, err error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls = append(s.calls, refreshCall{expiresAt: exp, err: err})
	}
}

func (s *refreshSpy) snapshot() []refreshCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]refreshCall, len(s.calls))
	copy(out, s.calls)
	return out
}

func newRefresherWithHook(t *testing.T, mc cache.Cache, fetch token.Fetcher, store token.Store,
	now func() time.Time, hook func(time.Time, error)) *token.Refresher {
	t.Helper()
	return newRefresherWithConfig(t, mc, token.Config{
		CacheKey:  "wxcp:test:token",
		LockKey:   "wxcp:test:lock",
		Early:     10 * time.Minute,
		LockTTL:   30 * time.Second,
		OnRefresh: hook,
	}, fetch, store, now)
}

// 取号成功应触发一次 OnRefresh，且带上新令牌的过期时刻、err 为 nil。
func TestOnRefreshFiresOnSuccessfulFetch(t *testing.T) {
	base := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	expires := base.Add(2 * time.Hour)
	spy := &refreshSpy{}

	r := newRefresherWithHook(t, cache.NewLocal(),
		func(context.Context) (string, time.Time, error) { return "tok-1", expires, nil },
		&fakeStore{}, func() time.Time { return base }, spy.hook())

	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("Value 应成功，实际 err = %v", err)
	}

	calls := spy.snapshot()
	if len(calls) != 1 {
		t.Fatalf("应触发 1 次 OnRefresh，实际 %d 次", len(calls))
	}
	if calls[0].err != nil {
		t.Fatalf("成功取号时 err 应为 nil，实际 %v", calls[0].err)
	}
	if !calls[0].expiresAt.Equal(expires) {
		t.Fatalf("应带上新令牌过期时刻 %v，实际 %v", expires, calls[0].expiresAt)
	}
}

// 取号失败同样要触发 —— 「反复取号失败」正是审计最该看见的信号。
func TestOnRefreshFiresOnFetchFailure(t *testing.T) {
	base := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	spy := &refreshSpy{}
	fetchErr := errors.New("微信接口炸了")

	r := newRefresherWithHook(t, cache.NewLocal(),
		func(context.Context) (string, time.Time, error) { return "", time.Time{}, fetchErr },
		&fakeStore{}, func() time.Time { return base }, spy.hook())

	if _, err := r.Value(context.Background()); err == nil {
		t.Fatal("Value 应失败")
	}

	calls := spy.snapshot()
	if len(calls) != 1 {
		t.Fatalf("应触发 1 次 OnRefresh，实际 %d 次", len(calls))
	}
	if !errors.Is(calls[0].err, fetchErr) {
		t.Fatalf("回调应收到取号错误，实际 %v", calls[0].err)
	}
}

// 持久化失败必须报成失败：token 确实取到了，但没落地，
// 回调若读到 nil 就会把「Redis 一丢就彻底没兜底」这件事记成成功。
func TestOnRefreshReportsPersistFailureAsError(t *testing.T) {
	base := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	spy := &refreshSpy{}
	saveErr := errors.New("落库失败")

	r := newRefresherWithHook(t, cache.NewLocal(),
		func(context.Context) (string, time.Time, error) { return "tok-1", base.Add(2 * time.Hour), nil },
		&fakeStore{saveErr: saveErr}, func() time.Time { return base }, spy.hook())

	if _, err := r.Value(context.Background()); err == nil {
		t.Fatal("持久化失败时 Value 应失败")
	}

	calls := spy.snapshot()
	if len(calls) != 1 {
		t.Fatalf("应触发 1 次 OnRefresh，实际 %d 次", len(calls))
	}
	if calls[0].err == nil {
		t.Fatal("持久化失败必须作为错误报给回调，否则会把「没有兜底」记成成功")
	}
}

// 缓存里还有新鲜令牌时根本没取号，不该触发回调 ——
// 否则每次读令牌都留一条「向微信取号」，那张表会彻底失真。
func TestOnRefreshDoesNotFireOnCacheHit(t *testing.T) {
	base := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	spy := &refreshSpy{}
	mc := cache.NewLocal()

	r := newRefresherWithHook(t, mc,
		func(context.Context) (string, time.Time, error) { return "tok-1", base.Add(2 * time.Hour), nil },
		&fakeStore{}, func() time.Time { return base }, spy.hook())

	// 第一次取号会触发一次。
	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("首次 Value 应成功，实际 err = %v", err)
	}
	// 之后全是缓存命中。
	for i := 0; i < 5; i++ {
		if _, err := r.Value(context.Background()); err != nil {
			t.Fatalf("第 %d 次 Value 应成功，实际 err = %v", i+2, err)
		}
	}

	if n := len(spy.snapshot()); n != 1 {
		t.Fatalf("只有首次取号该触发回调，实际触发 %d 次", n)
	}
}

// 没抢到刷新锁的实例是等别人刷完，自己并没有向微信要号，不该触发回调。
func TestOnRefreshDoesNotFireWhenLockNotAcquired(t *testing.T) {
	base := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	spy := &refreshSpy{}

	r := newRefresherWithHook(t, &fakeAlwaysLockedCache{Local: cache.NewLocal()},
		func(context.Context) (string, time.Time, error) { return "tok-1", base.Add(2 * time.Hour), nil },
		&fakeStore{}, func() time.Time { return base }, spy.hook())

	// 缓存空 + 锁被别人永久持有 → 走 waitForOther，最终等待预算耗尽而失败。
	_, _ = r.Value(context.Background())

	if n := len(spy.snapshot()); n != 0 {
		t.Fatalf("没抢到锁的实例没有取号，不该触发回调，实际触发 %d 次", n)
	}
}

// OnRefresh 为 nil 时一切照旧，不能 panic。
func TestNilOnRefreshIsSafe(t *testing.T) {
	base := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)

	r := newRefresherWithHook(t, cache.NewLocal(),
		func(context.Context) (string, time.Time, error) { return "tok-1", base.Add(2 * time.Hour), nil },
		&fakeStore{}, func() time.Time { return base }, nil)

	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("Value 应成功，实际 err = %v", err)
	}
}

// 回调自己 panic 不能把刷新流程带走：留痕失败绝不该反过来毁掉刷新成功这件事。
func TestOnRefreshPanicDoesNotBreakRefresh(t *testing.T) {
	base := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)

	r := newRefresherWithHook(t, cache.NewLocal(),
		func(context.Context) (string, time.Time, error) { return "tok-1", base.Add(2 * time.Hour), nil },
		&fakeStore{}, func() time.Time { return base },
		func(time.Time, error) { panic("审计组件炸了") })

	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("回调 panic 不该影响取号，实际 err = %v", err)
	}
	if got != "tok-1" {
		t.Fatalf("应照常返回新令牌，实际 %q", got)
	}
}

// ForceRefresh 也走同一条取号路径，同样要触发 —— 管理员那一次作废因此会落两行。
func TestOnRefreshFiresOnForceRefresh(t *testing.T) {
	base := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	spy := &refreshSpy{}

	r := newRefresherWithHook(t, cache.NewLocal(),
		func(context.Context) (string, time.Time, error) { return "tok-1", base.Add(2 * time.Hour), nil },
		&fakeStore{}, func() time.Time { return base }, spy.hook())

	if _, err := r.ForceRefresh(context.Background()); err != nil {
		t.Fatalf("ForceRefresh 应成功，实际 err = %v", err)
	}

	if n := len(spy.snapshot()); n != 1 {
		t.Fatalf("ForceRefresh 应触发 1 次回调，实际 %d 次", n)
	}
}
