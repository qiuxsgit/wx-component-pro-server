package token_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/token"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeStore 是内存版持久化兜底。
type fakeStore struct {
	mu        sync.Mutex
	value     string
	expiresAt time.Time
	has       bool
	saves     int
	saveErr   error // 非 nil 时 Save 恒失败，用于验证「持久化失败必须报错」
	clears    int
	clearErr  error // 非 nil 时 Clear 恒失败，用于验证「清库失败必须中止整趟」
}

func (s *fakeStore) Load(context.Context) (string, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.has {
		return "", time.Time{}, token.ErrNoStored
	}
	return s.value, s.expiresAt, nil
}

func (s *fakeStore) Save(_ context.Context, v string, exp time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saves++
	if s.saveErr != nil {
		return s.saveErr
	}
	s.value, s.expiresAt, s.has = v, exp, true
	return nil
}

func (s *fakeStore) Clear(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clears++
	if s.clearErr != nil {
		return s.clearErr
	}
	s.value, s.expiresAt, s.has = "", time.Time{}, false
	return nil
}

func (s *fakeStore) saveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saves
}

func (s *fakeStore) clearCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clears
}

// snapshot 返回持久化当前的 (值, 是否有值)。
func (s *fakeStore) snapshot() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.has
}

// fakeSetErrCache 包一层 *cache.Local，只让 Set（写缓存）失败，其它方法原样代理，
// 用于验证「写缓存失败只降级为 Warn，不影响 Value() 返回新值」。
type fakeSetErrCache struct {
	*cache.Local
	setErr error
}

func (f *fakeSetErrCache) Set(context.Context, string, string, time.Duration) error {
	return f.setErr
}

// fakeAlwaysLockedCache 让 SetNX 恒返回 (false, nil)，模拟刷新锁被别的实例永久持有，
// 用于验证 waitForOther 的等待预算耗尽分支。
type fakeAlwaysLockedCache struct {
	*cache.Local
}

func (f *fakeAlwaysLockedCache) SetNX(context.Context, string, string, time.Duration) (bool, error) {
	return false, nil
}

func newRefresher(t *testing.T, fetch token.Fetcher, store token.Store, now func() time.Time) *token.Refresher {
	t.Helper()
	return newRefresherWithConfig(t, cache.NewLocal(), token.Config{
		CacheKey: "wxcp:test:token",
		LockKey:  "wxcp:test:lock",
		Early:    10 * time.Minute,
		LockTTL:  30 * time.Second,
	}, fetch, store, now)
}

func newRefresherWithCache(t *testing.T, mc cache.Cache, fetch token.Fetcher, store token.Store, now func() time.Time) *token.Refresher {
	t.Helper()
	return newRefresherWithConfig(t, mc, token.Config{
		CacheKey: "wxcp:test:token",
		LockKey:  "wxcp:test:lock",
		Early:    10 * time.Minute,
		LockTTL:  30 * time.Second,
	}, fetch, store, now)
}

func newRefresherWithConfig(t *testing.T, mc cache.Cache, cfg token.Config, fetch token.Fetcher, store token.Store, now func() time.Time) *token.Refresher {
	t.Helper()
	r := token.New(mc, cfg, fetch, store, discardLogger())
	if now != nil {
		r.SetClock(now)
	}
	return r
}

// 缓存为空时必须去 fetch，并把结果写进缓存与持久化。
func TestValueFetchesWhenEmpty(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		atomic.AddInt32(&calls, 1)
		return "tok-1", base.Add(2 * time.Hour), nil
	}
	store := &fakeStore{}
	r := newRefresher(t, fetch, store, func() time.Time { return base })

	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}
	if got != "tok-1" {
		t.Fatalf("Value() = %q, want tok-1", got)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("fetch 调用 %d 次, want 1", n)
	}
	if store.saveCount() != 1 {
		t.Fatalf("Save 调用 %d 次, want 1（须落持久化兜底）", store.saveCount())
	}

	// 第二次读：剩余有效期充足，必须直接命中缓存，不再 fetch。
	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("第二次 Value() error = %v", err)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("第二次读后 fetch 共 %d 次, want 仍为 1", n)
	}
}

// 剩余 <= Early 且未过期：必须立刻返回旧值（不阻塞），并在后台刷新。
func TestValueReturnsStaleAndRefreshesInBackground(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	now := base
	clock := func() time.Time { return now }

	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			return "tok-1", now.Add(2 * time.Hour), nil
		}
		return "tok-2", now.Add(2 * time.Hour), nil
	}
	store := &fakeStore{}
	r := newRefresher(t, fetch, store, clock)

	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("首次 Value() error = %v", err)
	}

	// 时钟推进到"距过期只剩 5 分钟"，落进提前刷新窗口。
	now = base.Add(2*time.Hour - 5*time.Minute)

	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}
	// 关键：这一次必须拿到仍然有效的旧 token，而不是阻塞等待刷新。
	if got != "tok-1" {
		t.Fatalf("Value() = %q, want tok-1（提前刷新窗口内应返回旧值不阻塞）", got)
	}

	// 后台刷新最终会把新值写进缓存。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&calls) >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := atomic.LoadInt32(&calls); n < 2 {
		t.Fatalf("后台刷新未发生，fetch 共 %d 次", n)
	}
}

// Value() 在提前刷新窗口内必须立刻返回，绝不能等后台 fetch 跑完——这是这台状态机
// 最核心的"不阻塞"性质。fetch 故意做成明显耗时：若 refreshAsync 里少了 go 关键字
// （改成同步刷新），返回值与 fetch 次数都不会变，只有这里量的耗时会暴露问题。
func TestValueDoesNotBlockOnBackgroundRefresh(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	now := base
	clock := func() time.Time { return now }

	const fetchDelay = 500 * time.Millisecond
	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			return "tok-1", now.Add(2 * time.Hour), nil
		}
		time.Sleep(fetchDelay) // 模拟微信这次响应明显偏慢
		return "tok-2", now.Add(2 * time.Hour), nil
	}
	store := &fakeStore{}
	r := newRefresher(t, fetch, store, clock)

	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("首次 Value() error = %v", err)
	}

	// 时钟推进到"距过期只剩 5 分钟"，落进提前刷新窗口。
	now = base.Add(2*time.Hour - 5*time.Minute)

	start := time.Now()
	got, err := r.Value(context.Background())
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}
	if got != "tok-1" {
		t.Fatalf("Value() = %q, want tok-1", got)
	}

	// 耗时必须远小于 fetch 的耗时：如果这里退化成同步刷新，elapsed 会逼近 fetchDelay。
	const maxBlocking = 150 * time.Millisecond
	if elapsed >= maxBlocking {
		t.Fatalf("Value() 耗时 %s，want < %s（不阻塞：不应等待耗时 %s 的后台 fetch 完成）",
			elapsed, maxBlocking, fetchDelay)
	}

	// 等后台刷新真正跑完，避免 goroutine 泄漏影响后续用例。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&calls) >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := atomic.LoadInt32(&calls); n < 2 {
		t.Fatalf("后台刷新未发生，fetch 共 %d 次", n)
	}
}

// 已过期：必须同步刷新并返回新值。
func TestValueRefreshesSynchronouslyWhenExpired(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	now := base
	clock := func() time.Time { return now }

	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			return "tok-1", now.Add(time.Hour), nil
		}
		return "tok-2", now.Add(2 * time.Hour), nil
	}
	r := newRefresher(t, fetch, &fakeStore{}, clock)

	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("首次 Value() error = %v", err)
	}

	now = base.Add(2 * time.Hour) // 已过期

	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}
	if got != "tok-2" {
		t.Fatalf("Value() = %q, want tok-2（过期必须同步刷新）", got)
	}
}

// 并发过期读：只允许一个协程真去 fetch（单飞）。
func TestValueSingleFlightOnExpiry(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	now := base
	clock := func() time.Time { return now }

	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(30 * time.Millisecond) // 放大竞争窗口
		return "tok-new", now.Add(2 * time.Hour), nil
	}
	r := newRefresher(t, fetch, &fakeStore{}, clock)

	const n = 20
	var wg sync.WaitGroup
	errs := make([]error, n)
	vals := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			vals[i], errs[i] = r.Value(context.Background())
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个协程 Value() error = %v", i, err)
		}
		if vals[i] != "tok-new" {
			t.Fatalf("第 %d 个协程拿到 %q, want tok-new", i, vals[i])
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("fetch 调用 %d 次, want 1（单飞失效会把微信接口打爆）", got)
	}
}

// 缓存丢失但持久化里还有未过期的值：应从 Store 回源，不去 fetch。
func TestValueFallsBackToStore(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		atomic.AddInt32(&calls, 1)
		return "fresh", base.Add(2 * time.Hour), nil
	}
	store := &fakeStore{value: "from-db", expiresAt: base.Add(time.Hour), has: true}

	r := newRefresher(t, fetch, store, func() time.Time { return base })

	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}
	if got != "from-db" {
		t.Fatalf("Value() = %q, want from-db（Redis 丢了应从持久化回源）", got)
	}
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Fatalf("fetch 调用 %d 次, want 0", n)
	}
}

// fetch 失败必须把错误原样传出去，不能返回空值假装成功。
func TestValuePropagatesFetchError(t *testing.T) {
	wantErr := errors.New("ticket 尚未就绪")
	fetch := func(context.Context) (string, time.Time, error) {
		return "", time.Time{}, wantErr
	}
	r := newRefresher(t, fetch, &fakeStore{}, nil)

	got, err := r.Value(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Value() error = %v, want wrap %v", err, wantErr)
	}
	if got != "" {
		t.Fatalf("Value() = %q, want 空串（失败不得返回可用值）", got)
	}
}

// Invalidate 后下一次读必须重新 fetch（40001 自愈路径）。
func TestInvalidateForcesRefetch(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			return "tok-1", base.Add(2 * time.Hour), nil
		}
		return "tok-2", base.Add(2 * time.Hour), nil
	}
	store := &fakeStore{}
	r := newRefresher(t, fetch, store, func() time.Time { return base })

	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("首次 Value() error = %v", err)
	}
	if err := r.Invalidate(context.Background()); err != nil {
		t.Fatalf("Invalidate() error = %v", err)
	}

	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("Value() error = %v", err)
	}
	if got != "tok-2" {
		t.Fatalf("Value() = %q, want tok-2（Invalidate 后必须重取）", got)
	}
}

// ForceRefresh 必须**先清持久化再取号**，且不理会缓存里那份看着还新鲜的旧值。
//
// 这是整个人工作废功能唯一容易写错的地方，也是多实例部署下唯一有效的作废方式：
// storeInvalidated 只是进程内标志，别的实例并不知道 Store 已不可信。若持久化没被清掉，
// 另一台在「缓存已空、库里还脏」的空窗里就会把那个已失效的旧值读出来、回写进缓存，
// 作废白做。fetch 里的断言正是在钉这条时序 —— 取号发生时库里必须已经是空的。
func TestForceRefreshClearsStoreBeforeFetching(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	// 旧值距过期还有一小时：远在 Early(10m) 之外，看起来完全"新鲜"。
	// 现实里它已经被微信判定失效了，只是本地无从知道。
	store := &fakeStore{value: "stale-but-unexpired", expiresAt: base.Add(time.Hour), has: true}

	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		atomic.AddInt32(&calls, 1)
		if _, has := store.snapshot(); has {
			t.Error("取号时持久化里仍有旧值：必须先清持久化再取号，否则别的实例会把它复活")
		}
		return "fresh", base.Add(2 * time.Hour), nil
	}
	r := newRefresher(t, fetch, store, func() time.Time { return base })

	// 先读一次把旧值灌进缓存，构造出"缓存与持久化都是坏值"的真实现场。
	if got, err := r.Value(context.Background()); err != nil || got != "stale-but-unexpired" {
		t.Fatalf("预热 Value() = %q, err = %v, want stale-but-unexpired/nil", got, err)
	}

	expiresAt, err := r.ForceRefresh(context.Background())
	if err != nil {
		t.Fatalf("ForceRefresh() error = %v", err)
	}
	if want := base.Add(2 * time.Hour); !expiresAt.Equal(want) {
		t.Fatalf("ForceRefresh() expiresAt = %v, want %v", expiresAt, want)
	}
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("fetch 调用 %d 次, want 1（缓存里的旧值不该让它跳过取号）", n)
	}
	if store.clearCount() != 1 {
		t.Fatalf("Clear 调用 %d 次, want 1", store.clearCount())
	}
	if v, has := store.snapshot(); !has || v != "fresh" {
		t.Fatalf("持久化 = (%q, %v), want (fresh, true)（新值必须落库兜底）", v, has)
	}

	// 之后的读必须拿到新值。
	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("ForceRefresh 之后 Value() error = %v", err)
	}
	if got != "fresh" {
		t.Fatalf("ForceRefresh 之后 Value() = %q, want fresh", got)
	}
}

// 清持久化失败必须整趟中止，且**不能**已经把缓存删掉。
//
// 顺序反过来（先删缓存再清库）时，这种失败会留下最糟的状态：缓存空了、库里还是坏值，
// 下一次读直接从库里把坏值捞回来 —— 既没作废成功，还白丢了一份缓存。
func TestForceRefreshAbortsWhenStoreClearFails(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	wantErr := errors.New("db 不可写")
	store := &fakeStore{value: "old", expiresAt: base.Add(time.Hour), has: true, clearErr: wantErr}

	var calls int32
	fetch := func(context.Context) (string, time.Time, error) {
		atomic.AddInt32(&calls, 1)
		return "fresh", base.Add(2 * time.Hour), nil
	}
	r := newRefresher(t, fetch, store, func() time.Time { return base })

	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("预热 Value() error = %v", err)
	}

	if _, err := r.ForceRefresh(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("ForceRefresh() error = %v, want wrap %v", err, wantErr)
	}
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Fatalf("fetch 调用 %d 次, want 0（清库失败就不该继续往下走）", n)
	}

	// 缓存必须原封不动：拿得到旧值且没有触发取号，说明 Invalidate 没被执行。
	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("中止后 Value() error = %v", err)
	}
	if got != "old" {
		t.Fatalf("中止后 Value() = %q, want old（清库失败不得把缓存删掉）", got)
	}
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Fatalf("中止后 fetch 共 %d 次, want 0", n)
	}
}

// 取号失败要把错误原样报出去，且持久化保持已清空 —— 坏值不许因为这次失败又活回来。
//
// 代价是这段时间内没有可用令牌（ticket 未就绪时要等下一次推送）。这是刻意的：
// 走到这个端点的前提就是那个旧值已经不能用了，留着它只会让故障继续以别的面目出现。
func TestForceRefreshKeepsStoreClearedWhenFetchFails(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	wantErr := errors.New("ticket 尚未就绪")
	store := &fakeStore{value: "old", expiresAt: base.Add(time.Hour), has: true}
	fetch := func(context.Context) (string, time.Time, error) {
		return "", time.Time{}, wantErr
	}
	r := newRefresher(t, fetch, store, func() time.Time { return base })

	expiresAt, err := r.ForceRefresh(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("ForceRefresh() error = %v, want wrap %v", err, wantErr)
	}
	if !expiresAt.IsZero() {
		t.Fatalf("ForceRefresh() expiresAt = %v, want 零值（失败不得返回可用的过期时刻）", expiresAt)
	}
	if v, has := store.snapshot(); has {
		t.Fatalf("持久化 = (%q, true), want 已清空（取号失败不得让旧值复活）", v)
	}
}

// Store.Save 失败必须报错：持久化是 Redis 整体丢失后的唯一兜底，写不进去必须让调用方知道。
func TestValuePropagatesStoreSaveError(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	fetch := func(context.Context) (string, time.Time, error) {
		return "tok-1", base.Add(2 * time.Hour), nil
	}
	wantErr := errors.New("db 写入失败")
	store := &fakeStore{saveErr: wantErr}
	r := newRefresher(t, fetch, store, func() time.Time { return base })

	got, err := r.Value(context.Background())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Value() error = %v, want wrap %v", err, wantErr)
	}
	if got != "" {
		t.Fatalf("Value() = %q, want 空串（Save 失败不得返回可用值）", got)
	}
}

// 写缓存失败只应降级为 Warn 日志：Value() 仍必须把刚取到的新值成功返回，
// 因为持久化才是真相源，缓存写失败不影响正确性。
func TestValueSucceedsWhenCacheWriteFails(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	fetch := func(context.Context) (string, time.Time, error) {
		return "tok-1", base.Add(2 * time.Hour), nil
	}
	mc := &fakeSetErrCache{Local: cache.NewLocal(), setErr: errors.New("cache 写入失败")}
	store := &fakeStore{}
	r := newRefresherWithCache(t, mc, fetch, store, func() time.Time { return base })

	got, err := r.Value(context.Background())
	if err != nil {
		t.Fatalf("Value() error = %v, want nil（写缓存失败应降级为 Warn，不影响返回新值）", err)
	}
	if got != "tok-1" {
		t.Fatalf("Value() = %q, want tok-1", got)
	}
	if store.saveCount() != 1 {
		t.Fatalf("Save 调用 %d 次, want 1（缓存写失败不应影响持久化）", store.saveCount())
	}
}

// I3 回归：后台刷新协程收到的 ctx 必须带 deadline。原实现只用 context.WithoutCancel(ctx)，
// 它同时剥掉了 cancel 和 deadline——一旦协程内的调用（DB/微信）在网络分区时永久卡住，
// refreshing 的 key 就因 defer 到不了而永不清除，这个 token 从此再无后台刷新。
func TestRefreshAsyncContextHasDeadline(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	now := base
	clock := func() time.Time { return now }

	const lockTTL = 30 * time.Second
	deadlineCh := make(chan time.Time, 1)
	var calls int32
	fetch := func(ctx context.Context) (string, time.Time, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			return "tok-1", now.Add(2 * time.Hour), nil
		}
		dl, ok := ctx.Deadline()
		if !ok {
			t.Error("后台刷新收到的 ctx 没有 deadline")
		}
		deadlineCh <- dl
		return "tok-2", now.Add(2 * time.Hour), nil
	}
	store := &fakeStore{}
	r := newRefresherWithConfig(t, cache.NewLocal(), token.Config{
		CacheKey: "wxcp:test:token",
		LockKey:  "wxcp:test:lock",
		Early:    10 * time.Minute,
		LockTTL:  lockTTL,
	}, fetch, store, clock)

	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("首次 Value() error = %v", err)
	}

	// 时钟推进到"距过期只剩 5 分钟"，落进提前刷新窗口，触发后台刷新。
	now = base.Add(2*time.Hour - 5*time.Minute)
	start := time.Now()
	if _, err := r.Value(context.Background()); err != nil {
		t.Fatalf("Value() error = %v", err)
	}

	select {
	case dl := <-deadlineCh:
		if dl.After(start.Add(lockTTL + time.Second)) {
			t.Fatalf("deadline = %v，超出 LockTTL(%s) 太多", dl, lockTTL)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("后台刷新未在预期时间内跑到")
	}
}

// 刷新锁被别的实例永久占据（SetNX 恒不成功）：waitForOther 的等待预算耗尽后
// 必须明确返回"等待超时"错误，而不是死等或返回空值。
func TestValueTimesOutWaitingForOtherInstance(t *testing.T) {
	base := time.Date(2026, 8, 15, 10, 0, 0, 0, time.UTC)
	fetch := func(context.Context) (string, time.Time, error) {
		t.Fatal("锁被他人持有时不应自己去 fetch")
		return "", time.Time{}, nil
	}
	mc := &fakeAlwaysLockedCache{Local: cache.NewLocal()}
	store := &fakeStore{}
	// 用较短的 LockTTL 让等待预算派生得小，测试能快速跑完（见 Config.LockTTL 文档：
	// 等待预算由 LockTTL 派生，取 min(LockTTL, 5s)）。
	r := newRefresherWithConfig(t, mc, token.Config{
		CacheKey: "wxcp:test:token",
		LockKey:  "wxcp:test:lock",
		Early:    10 * time.Minute,
		LockTTL:  300 * time.Millisecond,
	}, fetch, store, func() time.Time { return base })

	got, err := r.Value(context.Background())
	if err == nil {
		t.Fatal("Value() error = nil, want 明确的等待超时错误")
	}
	if !strings.Contains(err.Error(), "超时") {
		t.Fatalf("Value() error = %v, want 包含“超时”字样", err)
	}
	if got != "" {
		t.Fatalf("Value() = %q, want 空串（超时不得返回可用值）", got)
	}
}
