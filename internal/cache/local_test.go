package cache_test

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func TestLocalSetGetDel(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	if _, ok, err := c.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("Get(missing) = ok %v err %v, want ok=false err=nil", ok, err)
	}
	if err := c.Set(ctx, "k", "v", time.Minute); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	got, ok, err := c.Get(ctx, "k")
	if err != nil || !ok || got != "v" {
		t.Fatalf("Get(k) = %q ok %v err %v, want \"v\" true nil", got, ok, err)
	}
	if err := c.Del(ctx, "k"); err != nil {
		t.Fatalf("Del() error = %v", err)
	}
	if _, ok, _ := c.Get(ctx, "k"); ok {
		t.Fatal("Get(k) after Del: ok = true, want false")
	}
}

func TestLocalGetExpired(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	if err := c.Set(ctx, "k", "v", time.Nanosecond); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	time.Sleep(time.Millisecond)

	if _, ok, _ := c.Get(ctx, "k"); ok {
		t.Fatal("过期后 Get ok = true, want false")
	}
}

func TestLocalSetNXAndReleaseLock(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	ok, err := c.SetNX(ctx, "lock", "tokenA", time.Minute)
	if err != nil || !ok {
		t.Fatalf("首次 SetNX = %v err %v, want true nil", ok, err)
	}
	ok, err = c.SetNX(ctx, "lock", "tokenB", time.Minute)
	if err != nil || ok {
		t.Fatalf("重复 SetNX = %v err %v, want false nil", ok, err)
	}

	// 持有者不匹配时不得释放，否则会误删别人的锁。
	if err := c.ReleaseLock(ctx, "lock", "tokenB"); err != nil {
		t.Fatalf("ReleaseLock(错误 token) error = %v, want nil", err)
	}
	if _, ok, _ := c.Get(ctx, "lock"); !ok {
		t.Fatal("错误 token 竟然释放了锁")
	}

	if err := c.ReleaseLock(ctx, "lock", "tokenA"); err != nil {
		t.Fatalf("ReleaseLock(正确 token) error = %v", err)
	}
	if _, ok, _ := c.Get(ctx, "lock"); ok {
		t.Fatal("正确 token 未能释放锁")
	}
}

func TestLocalIncr(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	for want := int64(1); want <= 3; want++ {
		got, err := c.Incr(ctx, "seq")
		if err != nil {
			t.Fatalf("Incr() error = %v", err)
		}
		if got != want {
			t.Fatalf("Incr() = %d, want %d", got, want)
		}
	}
}

// TestLocalIncrPreservesTTL 覆盖评审发现的语义偏离：Redis 的 INCR 不会清除键的 TTL，
// local 后端必须保持一致，否则「先 Set 带 TTL 再 Incr」会让键意外变成永久。
func TestLocalIncrPreservesTTL(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	if err := c.Set(ctx, "seq", "5", 50*time.Millisecond); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if _, err := c.Incr(ctx, "seq"); err != nil {
		t.Fatalf("Incr() error = %v", err)
	}
	// 留出远超过 TTL 的余量再检查，避免因调度抖动导致偶发失败。
	time.Sleep(300 * time.Millisecond)
	if _, ok, err := c.Get(ctx, "seq"); err != nil || ok {
		t.Fatalf("Incr 不应清除原 TTL：过期后 Get = ok %v err %v, want ok=false", ok, err)
	}
}

// TestLocalSetTTLNonPositiveNeverExpires 覆盖硬语义：ttl <= 0 表示永不过期。
func TestLocalSetTTLNonPositiveNeverExpires(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	if err := c.Set(ctx, "zero", "v", 0); err != nil {
		t.Fatalf("Set(ttl=0) error = %v", err)
	}
	if err := c.Set(ctx, "neg", "v", -time.Second); err != nil {
		t.Fatalf("Set(ttl<0) error = %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	if _, ok, err := c.Get(ctx, "zero"); err != nil || !ok {
		t.Fatalf("ttl=0 应永不过期: ok=%v err=%v, want true nil", ok, err)
	}
	if _, ok, err := c.Get(ctx, "neg"); err != nil || !ok {
		t.Fatalf("ttl<0 应永不过期: ok=%v err=%v, want true nil", ok, err)
	}
}

// TestLocalSetNXReacquireAfterExpiry 覆盖最要命的一条硬语义：SetNX 必须把已过期的键
// 当作不存在。错了就会「锁过期后再也抢不到」，单机短测试通常看不出来，必须靠真实过期验证。
func TestLocalSetNXReacquireAfterExpiry(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	ok, err := c.SetNX(ctx, "lock", "tokenA", 30*time.Millisecond)
	if err != nil || !ok {
		t.Fatalf("首次 SetNX = %v err %v, want true nil", ok, err)
	}
	// 留出远超过 TTL 的余量，确保锁已真正过期再重试。
	time.Sleep(300 * time.Millisecond)

	ok, err = c.SetNX(ctx, "lock", "tokenB", time.Minute)
	if err != nil || !ok {
		t.Fatalf("过期后重新 SetNX = %v err %v, want true nil：过期锁必须能被重新抢到", ok, err)
	}
	got, ok, err := c.Get(ctx, "lock")
	if err != nil || !ok || got != "tokenB" {
		t.Fatalf("Get(lock) = %q ok %v err %v, want \"tokenB\" true nil", got, ok, err)
	}
}

// TestLocalSetNXConcurrentOnlyOneWins 用 -race 实测并发正确性：N 个 goroutine 同时
// 对同一个键抢锁，必须恰好一个成功。
func TestLocalSetNXConcurrentOnlyOneWins(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	const n = 100
	var wg sync.WaitGroup
	var successCount int32
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			ok, err := c.SetNX(ctx, "concurrent-lock", fmt.Sprintf("token-%d", i), time.Minute)
			if err != nil {
				t.Errorf("SetNX() error = %v", err)
				return
			}
			if ok {
				atomic.AddInt32(&successCount, 1)
			}
		}(i)
	}
	wg.Wait()

	if successCount != 1 {
		t.Fatalf("并发 SetNX 成功次数 = %d, want 1", successCount)
	}
}

// TestLocalIncrConcurrent 用 -race 实测并发正确性：N 个 goroutine 同时对同一个键
// 自增，最终值必须恰好等于 N（不多不少，说明没有丢更新）。
func TestLocalIncrConcurrent(t *testing.T) {
	ctx := context.Background()
	c := cache.NewLocal()

	const n = 200
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			if _, err := c.Incr(ctx, "concurrent-counter"); err != nil {
				t.Errorf("Incr() error = %v", err)
			}
		}()
	}
	wg.Wait()

	got, ok, err := c.Get(ctx, "concurrent-counter")
	if err != nil || !ok {
		t.Fatalf("Get(concurrent-counter) = ok %v err %v, want true nil", ok, err)
	}
	if want := strconv.FormatInt(n, 10); got != want {
		t.Fatalf("并发 Incr 最终值 = %s, want %s", got, want)
	}
}
