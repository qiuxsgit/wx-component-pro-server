// Package cache 抽象缓存后端（进程内 / Redis），并把分布式锁语义收在接口内，
// 使业务层不感知 Redis 的 Lua 细节。
package cache

import (
	"context"
	"time"
)

// Cache 是缓存后端的统一接口。
type Cache interface {
	// Ping 探测后端是否可达。local 恒成功；redis 实际发一次 PING。
	// 供 New 在启动期探测用，避免「进程健康但每次调用都静默失败」的假活状态。
	Ping(ctx context.Context) error
	// Get 返回值与是否命中；未命中不算错误。
	Get(ctx context.Context, key string) (string, bool, error)
	// Set 写入并设置存活时间；ttl <= 0 表示不过期。
	Set(ctx context.Context, key, value string, ttl time.Duration) error
	// Del 删除键；键不存在不算错误。
	Del(ctx context.Context, key string) error
	// SetNX 仅在键不存在时写入，返回是否写成功。用于抢锁。
	SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	// ReleaseLock 仅当键的当前值等于 token 时才删除，避免误删他人持有的锁。
	// 键不存在或持有者不匹配都不算错误。
	ReleaseLock(ctx context.Context, key, token string) error
	// Incr 原子自增并返回新值，键不存在时从 0 开始。
	Incr(ctx context.Context, key string) (int64, error)
}
