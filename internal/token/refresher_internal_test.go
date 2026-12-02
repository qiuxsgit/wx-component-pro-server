package token

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

// noopStore 是本文件唯二用到的最小 Store：Load 恒报 ErrNoStored（不影响本测试，
// 因为下面场景走的是双检命中分支，根本不会调用 Load），Save 恒成功但不应被调用到。
type noopStore struct{}

func (noopStore) Load(context.Context) (string, time.Time, error) {
	return "", time.Time{}, ErrNoStored
}
func (noopStore) Save(context.Context, string, time.Time) error { return nil }
func (noopStore) Clear(context.Context) error                   { return nil }

// M3 回归：refreshSync 双检命中（抢到锁后发现缓存已经是别人刚刷新出来的新值）
// 时必须复位 storeInvalidated，否则该实例会在 Invalidate 之后长期不信任 Store——
// 之后每次缓存丢失都会跳过 Store 直接同步取号，即便 Store 里其实有可用值。
//
// 本文件是白盒测试（package token，而非 token_test）：refreshSync 是私有方法，
// 且要直接摆弄 storeInvalidated 这个私有字段来模拟"此前调用过 Invalidate"，
// 用公开 API 很难确定性地构造出双检命中这条时序，只能靠并发竞速，不稳定。
func TestRefreshSyncDoubleCheckHitResetsStoreInvalidated(t *testing.T) {
	mc := cache.NewLocal()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := Config{CacheKey: "wxcp:test:token", LockKey: "wxcp:test:lock", Early: 10 * time.Minute, LockTTL: 30 * time.Second}

	fetch := func(context.Context) (string, time.Time, error) {
		t.Fatal("双检命中时不应该真去 fetch")
		return "", time.Time{}, nil
	}
	r := New(mc, cfg, fetch, noopStore{}, logger)

	// 模拟"缓存里其实已经是新值"：直接写入一个远未过期的条目，
	// 相当于抢到锁之前别的实例（或本实例的上一轮）已经刷新完成。
	fresh := time.Now().Add(2 * time.Hour)
	if err := mc.Set(context.Background(), cfg.CacheKey, encode("tok-fresh", fresh), 2*time.Hour); err != nil {
		t.Fatalf("mc.Set() error = %v", err)
	}

	// 模拟此前调用过 Invalidate()，storeInvalidated 已经是 true。
	r.storeInvalidated.Store(true)

	got, _, err := r.refreshSync(context.Background())
	if err != nil {
		t.Fatalf("refreshSync() error = %v", err)
	}
	if got != "tok-fresh" {
		t.Fatalf("refreshSync() = %q, want tok-fresh（应命中双检直接返回缓存值）", got)
	}
	if r.storeInvalidated.Load() {
		t.Fatal("storeInvalidated 仍为 true：双检命中必须复位，否则该实例会长期不信任 Store")
	}
}
