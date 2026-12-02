// Package token 实现令牌的缓存与刷新状态机：提前刷新 + 单飞 + 不阻塞。
// component_access_token 与 authorizer_access_token 共用本实现，
// 各自只需提供"怎么去微信取"（Fetcher）与"怎么持久化兜底"（Store）。
package token

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

// ErrNoStored 表示持久化里尚无记录（例如服务刚上线）。
var ErrNoStored = errors.New("token: no stored value")

// Fetcher 去上游（微信）取一个新令牌及其过期时刻。
type Fetcher func(ctx context.Context) (value string, expiresAt time.Time, err error)

// Store 是持久化兜底：Redis 整体丢失时从这里回源。
type Store interface {
	Load(ctx context.Context) (value string, expiresAt time.Time, err error)
	Save(ctx context.Context, value string, expiresAt time.Time) error
	// Clear 清掉持久化里的值，让 Load 之后恒报 ErrNoStored。
	//
	// 只服务于 ForceRefresh 这一条路径：storeInvalidated 是进程内标志，
	// 多实例部署下作废必须落到共享存储上才算数，否则别的实例会把坏值复活。
	// 记录本来就不存在时应返回 nil —— 目标状态已经满足。
	Clear(ctx context.Context) error
}

// Config 是刷新器的参数。
type Config struct {
	CacheKey string        // 缓存键
	LockKey  string        // 刷新锁键
	Early    time.Duration // 提前刷新阈值：剩余有效期少于它就触发后台刷新
	LockTTL  time.Duration // 锁存活时间，需大于一次微信调用的最坏耗时

	// OnRefresh 在一次**真实取号**结束后触发（成功与失败都触发）。为 nil 即不触发。
	//
	// 没抢到锁而等别人刷完、以及双检命中缓存这两条出口都**不**触发：
	// 那两种情形本实例并没有向微信要过号，留痕会把「谁真的触发了轮换」记糊。
	//
	// 由两个 TokenService 在构造时注入 —— 只有它们知道这个 Refresher 刷的是哪一类
	// 令牌、哪个 appid。收纯函数而非某个具体接口，是为了保住本包「能用纯 fake 单测」
	// 的性质：fake 起来就是个闭包。
	//
	// [重要] 它在**持锁期间被同步调用**，实现必须非阻塞。往这里挂任何会打 DB 或网络
	// 的东西，都会拖长刷新锁的持有时间，进而拖长所有等锁实例的等待。
	OnRefresh func(expiresAt time.Time, err error)
}

// Refresher 按「提前刷新 + 单飞 + 不阻塞」提供令牌。
//
// 读路径三种情形：
//   - 剩余 > Early           → 直接返回缓存值
//   - 0 < 剩余 <= Early      → 返回旧值（仍有效），同时异步抢锁刷新，不阻塞调用方
//   - 已过期 / 无缓存        → 抢锁同步刷新（拿到锁后双检）；没抢到锁的短暂退避后重读缓存
//
// 之所以不阻塞：调用方（Java 老服务）每次调微信前都实时来问且不缓存、不重试，
// 阻塞等同于把微信接口的延迟直接传导成业务故障。
type Refresher struct {
	mc     cache.Cache
	cfg    Config
	fetch  Fetcher
	store  Store
	logger *slog.Logger

	nowMu sync.RWMutex
	now   func() time.Time

	// refreshing 防止同一进程内重复起后台刷新协程；跨进程由 Redis 锁兜底。
	refreshing sync.Map

	// storeInvalidated：Invalidate 显式作废后置 true，此时 Store 里的旧值不可信
	// （微信侧已判定 token 失效，与 Store 记录的 expiresAt 是否过期无关），
	// 缓存未命中时必须跳过 Store 直接同步刷新；一旦刷新成功重新持久化，复位为 false。
	// 零值 false 即“信任 Store”，故无需在 New 里显式初始化。
	storeInvalidated atomic.Bool
}

// New 构造刷新器。
func New(mc cache.Cache, cfg Config, fetch Fetcher, store Store, logger *slog.Logger) *Refresher {
	if cfg.Early <= 0 {
		cfg.Early = 10 * time.Minute
	}
	if cfg.LockTTL <= 0 {
		cfg.LockTTL = 30 * time.Second
	}
	return &Refresher{
		mc:     mc,
		cfg:    cfg,
		fetch:  fetch,
		store:  store,
		logger: logger,
		now:    time.Now,
	}
}

// SetClock 注入时钟，仅供测试使用，让过期逻辑可确定性验证。
func (r *Refresher) SetClock(now func() time.Time) {
	r.nowMu.Lock()
	defer r.nowMu.Unlock()
	r.now = now
}

func (r *Refresher) clock() time.Time {
	r.nowMu.RLock()
	defer r.nowMu.RUnlock()
	return r.now()
}

// Value 取当前可用令牌。
func (r *Refresher) Value(ctx context.Context) (string, error) {
	value, expiresAt, ok, err := r.readCache(ctx)
	if err != nil {
		return "", err
	}
	if !ok && !r.storeInvalidated.Load() {
		// 缓存没有，回持久化兜底。
		// 若刚被 Invalidate 过，Store 里可能还是那个被微信判定失效的旧值
		// （它的 expiresAt 尚未到期，看起来"新鲜"，但微信已拒绝），此时不可信，跳过直接同步刷新。
		value, expiresAt, err = r.readStore(ctx)
		if err != nil {
			return "", err
		}
		if value != "" {
			// 回填缓存，避免每次都打库。
			r.writeCache(ctx, value, expiresAt)
		}
	}

	now := r.clock()
	switch {
	case value != "" && expiresAt.Sub(now) > r.cfg.Early:
		return value, nil

	case value != "" && expiresAt.After(now):
		// 仍有效但进入提前刷新窗口：先把旧值给出去，后台去刷。
		r.refreshAsync(ctx)
		return value, nil

	default:
		// 已过期或从来没有：必须同步刷出来。
		value, _, err := r.refreshSync(ctx)
		return value, err
	}
}

// ForceRefresh 人工作废当前令牌并立即重新取号，返回新令牌的过期时刻。
//
// 与 Invalidate 的区别是它**持久且立即**：Invalidate 只删共享缓存键并置本进程的
// storeInvalidated，供 40001 自愈用；持久化里那份兜底值它碰不到。
//
// [重要] 三步顺序不可颠倒，先清持久化再删缓存。storeInvalidated 是进程内标志，
// 多实例部署下只有本实例知道"Store 不可信"。若先删缓存，另一台在「缓存已空、
// 持久化还脏」的空窗里读到的就是那个已失效的旧值，还会把它回写进缓存 ——
// 作废就此白做。先把持久化清干净，任何实例都无从复活它。
//
// 走 refreshSync 而非 Value：Value 在缓存里还有未过期旧值时会直接返回它，
// 而这里要的恰恰是"不管看起来多新鲜都重新取一个"。
//
// 返回值只有过期时刻，令牌本身不出这个函数 —— 它唯一的调用方是管理端，
// 那一侧的铁律是任何端点都不返回 token，连前 4 位都不返回。
func (r *Refresher) ForceRefresh(ctx context.Context) (time.Time, error) {
	if err := r.store.Clear(ctx); err != nil {
		return time.Time{}, fmt.Errorf("token.ForceRefresh 清持久化(%s): %w", r.cfg.CacheKey, err)
	}
	if err := r.Invalidate(ctx); err != nil {
		return time.Time{}, err
	}
	_, expiresAt, err := r.refreshSync(ctx)
	if err != nil {
		return time.Time{}, err
	}
	return expiresAt, nil
}

// Invalidate 作废缓存，强制下次重新取号。微信返回 40001/42001/40014 时调用。
//
// 同时标记 Store 暂不可信：微信是就当下这个值判定失效，与 Store 里记录的
// expiresAt 是否过期无关，下一次缓存未命中不能回源到这个刚被判定失效的旧值。
func (r *Refresher) Invalidate(ctx context.Context) error {
	if err := r.mc.Del(ctx, r.cfg.CacheKey); err != nil {
		return fmt.Errorf("token.Invalidate(%s): %w", r.cfg.CacheKey, err)
	}
	r.storeInvalidated.Store(true)
	r.logger.Warn("token: 令牌被作废，下次读取将强制重新取号", "key", r.cfg.CacheKey)
	return nil
}

func (r *Refresher) readCache(ctx context.Context) (string, time.Time, bool, error) {
	raw, ok, err := r.mc.Get(ctx, r.cfg.CacheKey)
	if err != nil {
		return "", time.Time{}, false, fmt.Errorf("token.readCache(%s): %w", r.cfg.CacheKey, err)
	}
	if !ok {
		return "", time.Time{}, false, nil
	}
	value, expiresAt, err := decode(raw)
	if err != nil {
		// 缓存内容损坏不应让整条链路失败：当作未命中，走重新取号。
		r.logger.Warn("token: 缓存内容无法解析，按未命中处理", "key", r.cfg.CacheKey, "err", err)
		return "", time.Time{}, false, nil
	}
	return value, expiresAt, true, nil
}

func (r *Refresher) readStore(ctx context.Context) (string, time.Time, error) {
	value, expiresAt, err := r.store.Load(ctx)
	if errors.Is(err, ErrNoStored) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("token.readStore: %w", err)
	}
	return value, expiresAt, nil
}

func (r *Refresher) writeCache(ctx context.Context, value string, expiresAt time.Time) {
	ttl := expiresAt.Sub(r.clock())
	if ttl <= 0 {
		return
	}
	if err := r.mc.Set(ctx, r.cfg.CacheKey, encode(value, expiresAt), ttl); err != nil {
		// 缓存写失败不致命：持久化才是真相源，下次读会回源。
		r.logger.Warn("token: 写缓存失败", "key", r.cfg.CacheKey, "err", err)
	}
}

// refreshAsync 起一个后台刷新，调用方不等待。同一进程内同一时刻只起一个。
func (r *Refresher) refreshAsync(ctx context.Context) {
	if _, loaded := r.refreshing.LoadOrStore(r.cfg.CacheKey, struct{}{}); loaded {
		return
	}
	// 后台协程活得比触发它的那次请求长，不能继承调用方的取消——请求结束时协程不该被打断。
	// 但 context.WithoutCancel 会把 cancel 和 deadline 一起剥掉：若不重新加一个 deadline，
	// 协程内的 DB/微信调用在网络分区时可能永久卡住，defer 到不了、refreshing 的 key 永不
	// Delete，这个 token 从此再也不会有后台刷新。用 LockTTL 做上限：它本就是"一次刷新最坏
	// 可以占多久锁"的既有约定，直接复用，不必新引入配置项。
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.cfg.LockTTL)
	go func() {
		defer cancel()
		defer r.refreshing.Delete(r.cfg.CacheKey)
		if _, _, err := r.refreshSync(bgCtx); err != nil {
			r.logger.Error("token: 后台刷新失败", "key", r.cfg.CacheKey, "err", err)
		}
	}()
}

// refreshSync 抢锁刷新。抢到锁的双检后真去取号；没抢到的短暂退避再读缓存。
//
// 一并返回过期时刻：ForceRefresh 要把它回给管理端，而令牌值本身不许出那一层。
// 从这里带出来比事后回读一次持久化更准 —— 双检命中与等锁成功两条路径下，
// 值是别的实例刚写的，回读会多一次 I/O 且可能读到再下一轮的结果。
func (r *Refresher) refreshSync(ctx context.Context) (string, time.Time, error) {
	lockToken, err := randomToken()
	if err != nil {
		return "", time.Time{}, err
	}

	got, err := r.mc.SetNX(ctx, r.cfg.LockKey, lockToken, r.cfg.LockTTL)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("token.refreshSync 抢锁: %w", err)
	}
	if !got {
		return r.waitForOther(ctx)
	}
	defer func() {
		if err := r.mc.ReleaseLock(ctx, r.cfg.LockKey, lockToken); err != nil {
			r.logger.Warn("token: 释放刷新锁失败", "key", r.cfg.LockKey, "err", err)
		}
	}()

	// 双检：等锁期间别人可能已经刷好了。
	if value, expiresAt, ok, err := r.readCache(ctx); err == nil && ok &&
		value != "" && expiresAt.Sub(r.clock()) > r.cfg.Early {
		// 命中意味着这份缓存是别的实例（或本实例的上一轮）刚刷新出来的新值，
		// Store 里对应的记录同样是新的、重新可信——不复位的话，一旦此前调用过
		// Invalidate，本实例会在 storeInvalidated=true 的状态下长期卡住，
		// 之后每次缓存丢失都会跳过 Store 直接同步取号，即便 Store 里其实有可用值。
		r.storeInvalidated.Store(false)
		return value, expiresAt, nil
	}

	// 从这里往下才是一次真实取号，OnRefresh 只覆盖这一段：
	// 上面两条出口（没抢到锁、双检命中缓存）本实例都没向微信要过号。
	value, expiresAt, err := r.fetchAndPersist(ctx)
	r.notifyRefresh(expiresAt, err)
	if err != nil {
		return "", time.Time{}, err
	}
	return value, expiresAt, nil
}

// fetchAndPersist 向微信取一次号并落地：写 Store、复位 storeInvalidated、写缓存、记日志。
//
// 从 refreshSync 里抽出来是为了让「一次真实取号」有一个单一的出入口 ——
// OnRefresh 要覆盖的正是这一段的全部出口，内联时 store.Save 那条 if 会用 := 遮蔽外层
// err，回调读到的就会是取号那一步的 nil，把「持久化失败」谎报成成功。
func (r *Refresher) fetchAndPersist(ctx context.Context) (string, time.Time, error) {
	value, expiresAt, err := r.fetch(ctx)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("token.refreshSync 取号: %w", err)
	}
	if value == "" {
		return "", time.Time{}, fmt.Errorf("token.refreshSync: 上游返回空令牌")
	}

	if err := r.store.Save(ctx, value, expiresAt); err != nil {
		// 持久化失败要报出去：它是 Redis 丢失后的唯一兜底。
		return "", time.Time{}, fmt.Errorf("token.refreshSync 持久化: %w", err)
	}
	// 持久化的是刚取到的新值，Store 重新可信。
	r.storeInvalidated.Store(false)
	r.writeCache(ctx, value, expiresAt)
	// 唯一职责就是签发 token 的服务，成功续期必须留痕：只有失败才记日志的话，
	// 运维完全无法回答"上次刷到 token 是什么时候"。凭据本身不打日志，只留长度。
	r.logger.Info("token: 刷新成功", "key", r.cfg.CacheKey, "expires_at", expiresAt, "len", len(value))
	return value, expiresAt, nil
}

// notifyRefresh 触发 OnRefresh。为 nil 即不触发。
//
// 回调自身 panic 不该把刷新流程带走 —— 刷新成功与否和「留痕成功与否」是两件事，
// 后者绝不能反过来毁掉前者。
func (r *Refresher) notifyRefresh(expiresAt time.Time, err error) {
	if r.cfg.OnRefresh == nil {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			r.logger.Error("token: OnRefresh 回调 panic", "key", r.cfg.CacheKey, "panic", p)
		}
	}()
	r.cfg.OnRefresh(expiresAt, err)
}

// waitForOther 等别的实例刷完。有界退避，避免锁持有者卡死时无限等待。
//
// 等待预算取 min(LockTTL, waitBudgetCap)：锁持有者最多持有 LockTTL，
// 在此之前放弃会把「持有者稍慢」误判成失败——而这台状态机的取舍是宁可慢、不要错。
// 同时设 5s 上限，避免单个 HTTP 请求被拖太久（调用方自己也有超时）。
// 轮询间隔固定 50ms，重试次数由预算换算得出。
func (r *Refresher) waitForOther(ctx context.Context) (string, time.Time, error) {
	const (
		interval      = 50 * time.Millisecond
		waitBudgetCap = 5 * time.Second
	)
	budget := r.cfg.LockTTL
	if budget > waitBudgetCap {
		budget = waitBudgetCap
	}
	attempts := int(budget / interval)
	if attempts < 1 {
		attempts = 1
	}
	for i := 0; i < attempts; i++ {
		select {
		case <-ctx.Done():
			return "", time.Time{}, fmt.Errorf("token.waitForOther: %w", ctx.Err())
		case <-time.After(interval):
		}
		value, expiresAt, ok, err := r.readCache(ctx)
		if err == nil && ok && value != "" && expiresAt.After(r.clock()) {
			return value, expiresAt, nil
		}
	}
	return "", time.Time{}, fmt.Errorf("token.waitForOther: 等待其它实例刷新超时（%s，预算 %s）", r.cfg.CacheKey, budget)
}

// 缓存值编码为 "<unixMilli>|<value>"，避免为一个字段引入 JSON。
func encode(value string, expiresAt time.Time) string {
	return strconv.FormatInt(expiresAt.UnixMilli(), 10) + "|" + value
}

func decode(raw string) (string, time.Time, error) {
	i := strings.IndexByte(raw, '|')
	if i < 0 {
		return "", time.Time{}, fmt.Errorf("token.decode: 缺少分隔符")
	}
	ms, err := strconv.ParseInt(raw[:i], 10, 64)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("token.decode: 过期时间非法: %w", err)
	}
	return raw[i+1:], time.UnixMilli(ms), nil
}

func randomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("token.randomToken: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}
