package cache

import (
	"context"
	"strconv"
	"sync"
	"time"
)

type localEntry struct {
	value    string
	expireAt time.Time // 零值表示永不过期
}

func (e localEntry) expired(now time.Time) bool {
	return !e.expireAt.IsZero() && now.After(e.expireAt)
}

// Local 是进程内缓存，仅供单实例开发/测试使用。
// 多实例部署必须用 Redis：本实现的锁与自增不跨进程。
type Local struct {
	mu      sync.Mutex
	data    map[string]localEntry
	indexes map[string]localIndex
}

// NewLocal 构造进程内缓存。
func NewLocal() *Local {
	return &Local{
		data:    make(map[string]localEntry),
		indexes: make(map[string]localIndex),
	}
}

var _ Cache = (*Local)(nil)

// Ping 对进程内缓存恒成功：没有外部依赖可探测。
func (l *Local) Ping(_ context.Context) error {
	return nil
}

func (l *Local) Get(_ context.Context, key string) (string, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	e, ok := l.data[key]
	if !ok {
		return "", false, nil
	}
	if e.expired(time.Now()) {
		delete(l.data, key)
		return "", false, nil
	}
	return e.value, true, nil
}

func (l *Local) Set(_ context.Context, key, value string, ttl time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.data[key] = newEntry(value, ttl)
	return nil
}

func (l *Local) Del(_ context.Context, key string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.data, key)
	return nil
}

func (l *Local) SetNX(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if e, ok := l.data[key]; ok && !e.expired(time.Now()) {
		return false, nil
	}
	l.data[key] = newEntry(value, ttl)
	return true, nil
}

func (l *Local) ReleaseLock(_ context.Context, key, token string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if e, ok := l.data[key]; ok && e.value == token {
		delete(l.data, key)
	}
	return nil
}

func (l *Local) Incr(_ context.Context, key string) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	var cur int64
	var expireAt time.Time
	if e, ok := l.data[key]; ok && !e.expired(time.Now()) {
		// 非数值内容视为从 0 重新计数，与 Redis 的报错行为不同，
		// 但 local 仅用于开发，简化处理。
		cur, _ = strconv.ParseInt(e.value, 10, 64)
		// 保留原 entry 的过期时间：Redis 的 INCR 不会清除 TTL，
		// local 后端必须保持一致语义，否则换后端会出现「Incr 后键变永久」的诡异 bug。
		expireAt = e.expireAt
	}
	cur++
	l.data[key] = localEntry{value: strconv.FormatInt(cur, 10), expireAt: expireAt}
	return cur, nil
}

func newEntry(value string, ttl time.Duration) localEntry {
	e := localEntry{value: value}
	if ttl > 0 {
		e.expireAt = time.Now().Add(ttl)
	}
	return e
}
