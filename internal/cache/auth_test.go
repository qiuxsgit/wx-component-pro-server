package cache_test

import (
	"crypto/rand"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func TestAtomicCache(t *testing.T) {
	t.Run("Local", func(t *testing.T) {
		testAtomicCache(t, cache.NewLocal())
	})
	t.Run("Redis", func(t *testing.T) {
		addr := os.Getenv("WXC_TEST_REDIS_ADDR")
		if addr == "" {
			t.Skip("WXC_TEST_REDIS_ADDR is unset")
		}
		c := cache.NewRedis(addr, "", 0)
		if err := c.Ping(t.Context()); err != nil {
			t.Fatal(err)
		}
		testAtomicCache(t, c)
	})
}

func testAtomicCache(t *testing.T, c cache.Cache) {
	t.Parallel()
	ctx := t.Context()
	prefix := "wxcp:test:" + rand.Text() + ":"
	const ttl = 3 * time.Second

	set := func(t *testing.T, key, value string, expiry time.Duration) {
		t.Helper()
		if err := c.Set(ctx, key, value, expiry); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, key, want string, found bool) {
		t.Helper()
		value, ok, err := c.Get(ctx, key)
		if err != nil || ok != found || value != want {
			t.Fatalf("Get = (%q, %v, %v), want (%q, %v, nil)", value, ok, err, want, found)
		}
	}

	t.Run("RefreshIfEqual never revives a missing or replaced value", func(t *testing.T) {
		key := prefix + "refresh"
		if ok, err := c.RefreshIfEqual(ctx, key, "v1", ttl); err != nil || ok {
			t.Fatalf("missing: %v %v", ok, err)
		}
		set(t, key, "v2", 100*time.Millisecond)
		if ok, err := c.RefreshIfEqual(ctx, key, "v1", ttl); err != nil || ok {
			t.Fatalf("changed: %v %v", ok, err)
		}
		if ok, err := c.RefreshIfEqual(ctx, key, "v2", ttl); err != nil || !ok {
			t.Fatalf("current: %v %v", ok, err)
		}
		time.Sleep(150 * time.Millisecond)
		check(t, key, "v2", true)
	})

	t.Run("GetDel consumes once", func(t *testing.T) {
		t.Parallel()
		key := prefix + "once"
		set(t, key, "", ttl)

		var winners atomic.Int32
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				value, ok, err := c.GetDel(ctx, key)
				if err != nil || value != "" {
					t.Errorf("GetDel = (%q, %v, %v)", value, ok, err)
				}
				if ok {
					winners.Add(1)
				}
			})
		}
		wg.Wait()
		if n := winners.Load(); n != 1 {
			t.Fatalf("GetDel hits = %d, want 1", n)
		}
	})

	t.Run("CompareAndSwap retains the original expiration", func(t *testing.T) {
		t.Parallel()
		key := prefix + "cas"
		if ok, err := c.CompareAndSwap(ctx, key, "", "v"); err != nil || ok {
			t.Fatalf("CAS on absent key = (%v, %v), want (false, nil)", ok, err)
		}
		set(t, key, "original", 400*time.Millisecond)
		if ok, err := c.CompareAndSwap(ctx, key, "wrong", "v"); err != nil || ok {
			t.Fatalf("CAS mismatch = (%v, %v), want (false, nil)", ok, err)
		}
		if ok, err := c.CompareAndSwap(ctx, key, "original", "updated"); err != nil || !ok {
			t.Fatalf("CAS match = (%v, %v), want (true, nil)", ok, err)
		}
		check(t, key, "updated", true)
		time.Sleep(500 * time.Millisecond)
		check(t, key, "", false)

		set(t, key, "original", ttl)
		if ok, err := c.CompareAndSwap(ctx, key, "original", ""); err != nil || !ok {
			t.Fatalf("CAS deletion = (%v, %v), want (true, nil)", ok, err)
		}
		check(t, key, "", false)
	})

	t.Run("IncrWithTTL refreshes expiration", func(t *testing.T) {
		t.Parallel()
		key := prefix + "counter"
		if n, err := c.IncrWithTTL(ctx, key, 400*time.Millisecond); err != nil || n != 1 {
			t.Fatalf("IncrWithTTL new = (%d, %v), want (1, nil)", n, err)
		}
		if n, err := c.IncrWithTTL(ctx, key, ttl); err != nil || n != 2 {
			t.Fatalf("IncrWithTTL existing = (%d, %v), want (2, nil)", n, err)
		}
		time.Sleep(500 * time.Millisecond)
		check(t, key, "2", true)
	})

	t.Run("quota reserves together and refunds", func(t *testing.T) {
		t.Parallel()
		first, second := prefix+"first", prefix+"second"
		quotas := []cache.Quota{{Key: first, Limit: 2, TTL: ttl}, {Key: second, Limit: 1, TTL: ttl}}
		if i, err := c.TakeQuota(ctx, quotas); err != nil || i != -1 {
			t.Fatalf("TakeQuota = (%d, %v), want (-1, nil)", i, err)
		}
		if i, err := c.TakeQuota(ctx, quotas); err != nil || i != 1 {
			t.Fatalf("TakeQuota when full = (%d, %v), want (1, nil)", i, err)
		}
		check(t, first, "1", true)
		check(t, second, "1", true)

		set(t, first, "2", 400*time.Millisecond)
		if err := c.ReturnQuota(ctx, []string{first, second, prefix + "unknown"}); err != nil {
			t.Fatal(err)
		}
		check(t, first, "1", true)
		check(t, second, "", false)
		check(t, prefix+"unknown", "", false)
		time.Sleep(500 * time.Millisecond)
		check(t, first, "", false)
	})

	t.Run("quota reservation retains the initial expiration", func(t *testing.T) {
		t.Parallel()
		key := prefix + "quota-ttl"
		quotas := []cache.Quota{{Key: key, Limit: 3, TTL: 400 * time.Millisecond}}
		if i, err := c.TakeQuota(ctx, quotas); err != nil || i != -1 {
			t.Fatalf("TakeQuota = (%d, %v), want (-1, nil)", i, err)
		}
		quotas[0].TTL = ttl
		if i, err := c.TakeQuota(ctx, quotas); err != nil || i != -1 {
			t.Fatalf("TakeQuota = (%d, %v), want (-1, nil)", i, err)
		}
		time.Sleep(500 * time.Millisecond)
		check(t, key, "", false)
	})

	t.Run("quota checks repeated keys before reserving", func(t *testing.T) {
		t.Parallel()
		key := prefix + "repeat"
		quotas := []cache.Quota{{Key: key, Limit: 1, TTL: ttl}, {Key: key, Limit: 1, TTL: ttl}}
		if i, err := c.TakeQuota(ctx, quotas); err != nil || i != 1 {
			t.Fatalf("TakeQuota with repeated key = (%d, %v), want (1, nil)", i, err)
		}
		check(t, key, "", false)
	})

	t.Run("invalid quota counter leaves other counters alone", func(t *testing.T) {
		t.Parallel()
		first, invalid := prefix+"valid-refund", prefix+"invalid-refund"
		set(t, first, "1", ttl)
		set(t, invalid, "bad", ttl)
		quotas := []cache.Quota{{Key: first, Limit: 2, TTL: ttl}, {Key: invalid, Limit: 2, TTL: ttl}}
		if _, err := c.TakeQuota(ctx, quotas); err == nil {
			t.Fatal("TakeQuota accepted invalid counter")
		}
		check(t, first, "1", true)
		if err := c.ReturnQuota(ctx, []string{first, invalid}); err == nil {
			t.Fatal("ReturnQuota accepted invalid counter")
		}
		check(t, first, "1", true)
	})

	t.Run("indexed renewal and removal", func(t *testing.T) {
		t.Parallel()
		first, second, independent := prefix+"s1", prefix+"s2", prefix+"s3"
		idxPrefix := prefix + "index:"
		index := idxPrefix + "account"
		if err := c.SetIndexed(ctx, first, index, "account", 400*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if value, ok, err := c.GetIndexed(ctx, first, idxPrefix, ttl); err != nil || !ok || value != "account" {
			t.Fatalf("GetIndexed = (%q, %v, %v), want (account, true, nil)", value, ok, err)
		}
		if err := c.SetIndexed(ctx, second, index, "account", 400*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if err := c.DelIndexed(ctx, second, idxPrefix); err != nil {
			t.Fatal(err)
		}
		// Reusing the key under another index must survive deleting the old index.
		if err := c.SetIndexed(ctx, second, idxPrefix+"other", "other", ttl); err != nil {
			t.Fatal(err)
		}
		if err := c.SetIndexed(ctx, independent, idxPrefix+"other", "other", ttl); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		check(t, first, "account", true)
		if err := c.DelIndex(ctx, index); err != nil {
			t.Fatal(err)
		}
		if value, ok, err := c.GetIndexed(ctx, first, idxPrefix, ttl); err != nil || ok || value != "" {
			t.Fatalf("GetIndexed after DelIndex = (%q, %v, %v), want (empty, false, nil)", value, ok, err)
		}
		check(t, second, "other", true)
		check(t, independent, "other", true)
		if err := c.DelIndex(ctx, idxPrefix+"other"); err != nil {
			t.Fatal(err)
		}
		check(t, second, "", false)
		check(t, independent, "", false)
	})
}
