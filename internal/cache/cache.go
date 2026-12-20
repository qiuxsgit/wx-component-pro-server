// Package cache 抽象缓存后端（进程内 / Redis），并把分布式锁语义收在接口内，
// 使业务层不感知 Redis 的 Lua 细节。
package cache

import (
	"context"
	"time"
)

// Quota 表示一个计数键的上限，以及首次使用时设置的存活时间。
type Quota struct {
	Key   string
	Limit int64
	TTL   time.Duration
}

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
	// GetDel 原子地返回并删除键。
	GetDel(ctx context.Context, key string) (string, bool, error)
	// CompareAndSwap 仅更新存在且等于 old 的键，保留原 TTL。next 为空时删除键。
	CompareAndSwap(ctx context.Context, key, old, next string) (bool, error)
	// RefreshIfEqual 仅在键仍存在且值未变时原子续期；过期键不会重建。
	RefreshIfEqual(ctx context.Context, key, value string, ttl time.Duration) (bool, error)
	// IncrWithTTL 原子自增并刷新 TTL。
	IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error)
	// TakeQuota 全部检查通过后才自增。返回首个用尽额度的下标，成功时返回 -1。
	TakeQuota(ctx context.Context, quotas []Quota) (int, error)
	// ReturnQuota 退回已预留的额度，保留计数的 TTL，计数归零时删除键。
	ReturnQuota(ctx context.Context, keys []string) error
	// SetIndexed 写入键并登记到索引，索引的存活时间覆盖其成员。
	SetIndexed(ctx context.Context, key, index, value string, ttl time.Duration) error
	// GetIndexed 读取并续期，索引键由 indexPrefix 和存储值拼接。
	GetIndexed(ctx context.Context, key, indexPrefix string, ttl time.Duration) (string, bool, error)
	// DelIndexed 删除键及其在 indexPrefix + 存储值对应索引中的记录。
	DelIndexed(ctx context.Context, key, indexPrefix string) error
	// DelIndex 删除索引及其所有成员键。
	DelIndex(ctx context.Context, index string) error
}
