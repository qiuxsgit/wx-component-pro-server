package cache

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"
)

type localIndex struct {
	keys     map[string]struct{}
	expireAt time.Time
}

func (i localIndex) live(now time.Time) bool {
	return i.keys != nil && (i.expireAt.IsZero() || now.Before(i.expireAt))
}

func (l *Local) GetDel(_ context.Context, key string) (string, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	e, ok := l.data[key]
	delete(l.data, key)
	if !ok || e.expired(time.Now()) {
		return "", false, nil
	}
	return e.value, true, nil
}

func (l *Local) CompareAndSwap(_ context.Context, key, old, next string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	e, ok := l.data[key]
	if !ok || e.expired(time.Now()) || e.value != old {
		return false, nil
	}
	if next == "" {
		delete(l.data, key)
	} else {
		e.value = next
		l.data[key] = e
	}
	return true, nil
}

func (l *Local) RefreshIfEqual(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.data[key]
	if !ok || e.expired(time.Now()) || e.value != value {
		return false, nil
	}
	l.data[key] = newEntry(value, ttl)
	return true, nil
}

func (l *Local) IncrWithTTL(_ context.Context, key string, ttl time.Duration) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.count(key, time.Now())
	if err != nil {
		return 0, fmt.Errorf("cache.Local.IncrWithTTL: %w", err)
	}
	if n == math.MaxInt64 {
		return 0, fmt.Errorf("cache.Local.IncrWithTTL: integer overflow")
	}
	n++
	l.data[key] = newEntry(strconv.FormatInt(n, 10), ttl)
	return n, nil
}

func (l *Local) TakeQuota(_ context.Context, quotas []Quota) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	counts := make(map[string]int64, len(quotas))
	for i, quota := range quotas {
		n, checked := counts[quota.Key]
		if !checked {
			var err error
			n, err = l.count(quota.Key, now)
			if err != nil {
				return -1, fmt.Errorf("cache.Local.TakeQuota: %w", err)
			}
		}
		if n >= quota.Limit {
			return i, nil
		}
		counts[quota.Key] = n + 1
	}
	for _, quota := range quotas {
		n, pending := counts[quota.Key]
		if !pending {
			continue
		}
		delete(counts, quota.Key)
		entry, ok := l.data[quota.Key]
		value := strconv.FormatInt(n, 10)
		if !ok || entry.expired(now) {
			entry = newEntry(value, quota.TTL)
		} else {
			entry.value = value
		}
		l.data[quota.Key] = entry
	}
	return -1, nil
}

func (l *Local) ReturnQuota(_ context.Context, keys []string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	counts := make(map[string]int64, len(keys))
	for _, key := range keys {
		n, checked := counts[key]
		if !checked {
			var err error
			n, err = l.count(key, now)
			if err != nil {
				return fmt.Errorf("cache.Local.ReturnQuota: %w", err)
			}
		}
		counts[key] = max(n, 1) - 1
	}
	for key, count := range counts {
		if count == 0 {
			delete(l.data, key)
		} else {
			entry := l.data[key]
			entry.value = strconv.FormatInt(count, 10)
			l.data[key] = entry
		}
	}
	return nil
}

// count reads a counter with l.mu held.
func (l *Local) count(key string, now time.Time) (int64, error) {
	if entry, ok := l.data[key]; ok && !entry.expired(now) {
		n, err := strconv.ParseInt(entry.value, 10, 64)
		if err != nil || entry.value != strconv.FormatInt(n, 10) {
			return 0, fmt.Errorf("invalid integer counter")
		}
		return n, nil
	}
	return 0, nil
}

func (l *Local) SetIndexed(_ context.Context, key, index, value string, ttl time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry := newEntry(value, ttl)
	i := l.indexes[index]
	if !i.live(time.Now()) {
		i = localIndex{keys: make(map[string]struct{}), expireAt: entry.expireAt}
	}
	i.keys[key] = struct{}{}
	i.extend(entry.expireAt)
	l.indexes[index] = i
	l.data[key] = entry
	return nil
}

func (l *Local) GetIndexed(_ context.Context, key, indexPrefix string, ttl time.Duration) (string, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	e, ok := l.data[key]
	if !ok || e.expired(now) {
		delete(l.data, key)
		return "", false, nil
	}
	e = newEntry(e.value, ttl)
	l.data[key] = e
	index := indexPrefix + e.value
	if i := l.indexes[index]; i.live(now) {
		i.extend(e.expireAt)
		l.indexes[index] = i
	}
	return e.value, true, nil
}

func (l *Local) DelIndexed(_ context.Context, key, indexPrefix string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	e, ok := l.data[key]
	delete(l.data, key)
	if ok && !e.expired(time.Now()) {
		index := indexPrefix + e.value
		i := l.indexes[index]
		delete(i.keys, key)
		if len(i.keys) == 0 {
			delete(l.indexes, index)
		}
	}
	return nil
}

func (l *Local) DelIndex(_ context.Context, index string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if i := l.indexes[index]; i.live(time.Now()) {
		for key := range i.keys {
			delete(l.data, key)
		}
	}
	delete(l.indexes, index)
	return nil
}

func (i *localIndex) extend(expireAt time.Time) {
	if expireAt.IsZero() || (!i.expireAt.IsZero() && expireAt.After(i.expireAt)) {
		i.expireAt = expireAt
	}
}
