package tokenaudit

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// Recorder 收一条审计记录。
//
// [重要] 刻意不收 ctx、不返回错误：
//
//   - 不收 ctx —— 调用方的 ctx 随时可能被取消（微信 5 秒断连那一类），
//     审计记录不该跟着死。与 callback/pipeline.go 用 context.WithoutCancel 同一条论证。
//   - 不返回错误 —— 在语法层面堵死「审计失败连累令牌接口」这件事，
//     调用点想处理也没得处理。
type Recorder interface {
	Record(r Record)
}

// Nop 是 TOKEN_AUDIT_ENABLED=false 时装配的空实现。
// 有了它，四个采集点的代码在开关两侧完全一致，不必各自判空。
type Nop struct{}

// Record 丢弃这条记录。
func (Nop) Record(Record) {}

// Store 是 Async 落库所需的最小能力。收接口而非 *Repository，
// 单测才能用纯 fake 跑完整条管线（含失败路径）。
type Store interface {
	BatchInsert(ctx context.Context, recs []Record) error
}

// flushTimeout 是单次落库的超时。
//
// 刻意是常量而非配置项：它既不该被调到很短（落库被自己掐断，审计白丢），
// 也不该被调到很长（关闭时 drain 会拖着进程不退）。3 秒对一条批量 INSERT
// 是非常宽裕的，真要超这个数说明 DB 已经出问题了，那时丢批比堆积更安全。
const flushTimeout = 3 * time.Second

// Config 是异步管道的参数。各项的取值范围由 internal/config 在启动期校验。
type Config struct {
	// QueueSize 是内存队列容量。满了就丢，不阻塞热路径。
	QueueSize int
	// BatchSize 是攒够多少条立刻落一批。
	BatchSize int
	// FlushInterval 是攒不够批时的兜底落库间隔。
	FlushInterval time.Duration
}

// Async 是 Recorder 的异步实现：热路径只做一次 channel send，
// 落库交给后台 worker 批量进行。
type Async struct {
	store  Store
	cfg    Config
	logger *slog.Logger

	ch   chan Record
	done chan struct{}
	once sync.Once
	wg   sync.WaitGroup

	dropped atomic.Int64

	// now 可替换，供单测用手动时钟。
	now func() time.Time
}

// NewAsync 构造异步 Recorder。它尚未启动，需再调 Start。
func NewAsync(store Store, cfg Config, logger *slog.Logger) *Async {
	// 兜底：零值 Config 会让 time.NewTicker(0) 直接 panic。启动期校验已经拦了越界值，
	// 这里再护一道是因为 panic 在审计组件里是完全不可接受的失败模式。
	if cfg.QueueSize < 1 {
		cfg.QueueSize = 1
	}
	if cfg.BatchSize < 1 {
		cfg.BatchSize = 1
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = time.Second
	}
	return &Async{
		store:  store,
		cfg:    cfg,
		logger: logger,
		ch:     make(chan Record, cfg.QueueSize),
		done:   make(chan struct{}),
		now:    time.Now,
	}
}

// SetClock 替换时钟，仅供测试。
func (a *Async) SetClock(now func() time.Time) { a.now = now }

// Start 拉起后台 worker。
func (a *Async) Start() {
	a.wg.Add(1)
	go a.run()
}

// Record 把一条记录塞进队列。
//
// [重要] 非阻塞：队列满就丢并计数，永不阻塞热路径。审计拖垮令牌接口是比
// 丢几条审计严重得多的故障——令牌接口是下游所有微信调用的前置依赖。
func (a *Async) Record(r Record) {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = a.now()
	}
	select {
	case a.ch <- r:
	default:
		a.dropped.Add(1)
	}
}

// Close 停掉 worker：发 done 信号，让它把队列里剩下的 drain 完再落最后一批。
//
// [重要] 刻意不关闭 a.ch。关了的话任何漏网的 Record 调用会 panic，
// 而 panic 在一个审计组件里完全不可接受。不关的代价只是「done 之后才到的记录被丢弃」，
// 而调用方（cmd/server/main.go）保证在 srv.Shutdown 返回之后才调 Close，
// 那时已经没有请求还在写了。
//
// ctx 到期即放弃等待并返回其错误，worker 可能仍在收尾——这是刻意的：
// 关闭流程不该被一个卡住的 DB 无限期拖住。
func (a *Async) Close(ctx context.Context) error {
	a.once.Do(func() { close(a.done) })

	waited := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(waited)
	}()

	select {
	case <-waited:
		return nil
	case <-ctx.Done():
		a.logger.Warn("tokenaudit: 关闭超时，队列中剩余记录可能未落库")
		return ctx.Err()
	}
}

// run 是 worker 主循环：来记录就攒，攒够批就落，ticker 到点就落，收到 done 就收尾。
func (a *Async) run() {
	defer a.wg.Done()

	ticker := time.NewTicker(a.cfg.FlushInterval)
	defer ticker.Stop()

	buf := make([]Record, 0, a.cfg.BatchSize)
	for {
		select {
		case r := <-a.ch:
			buf = append(buf, r)
			if len(buf) >= a.cfg.BatchSize {
				buf = a.flush(buf)
			}
		case <-ticker.C:
			buf = a.flush(buf)
		case <-a.done:
			buf = a.drain(buf)
			a.flush(buf)
			return
		}
	}
}

// drain 把队列里当前积压的记录全部取出，攒满一批就先落一批。
func (a *Async) drain(buf []Record) []Record {
	for {
		select {
		case r := <-a.ch:
			buf = append(buf, r)
			if len(buf) >= a.cfg.BatchSize {
				buf = a.flush(buf)
			}
		default:
			return buf
		}
	}
}

// flush 落一批并返回清空后的缓冲区（复用底层数组，避免每批重新分配）。
//
// [重要] 落库失败就丢掉这一批，不重试、不回队列。回队列会在 DB 持续故障时形成
// 正反馈：队列永远满 → 丢得更多 → 日志刷屏。审计是尽力而为，这个取舍在选定
// 「异步批量」这条路时就定了。
func (a *Async) flush(buf []Record) []Record {
	a.reportDropped()
	if len(buf) == 0 {
		return buf
	}

	// 用全新的 Background 而非任何调用方的 ctx：Record 压根不收 ctx，
	// 落库不该被某个早已返回的 HTTP 请求的生命周期牵连。
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()

	if err := a.store.BatchInsert(ctx, buf); err != nil {
		// 带上首条的 caller/appid：整批同时丢，有个样本才能判断丢的是哪一类流量。
		a.logger.Error("tokenaudit: 落库失败，整批丢弃",
			"count", len(buf),
			"first_caller", buf[0].Caller,
			"first_appid", buf[0].TargetAppID,
			"err", err)
	}
	return buf[:0]
}

// reportDropped 把累计丢弃数报一次并归零。
//
// [重要] 只在 flush 节奏上报，不是每丢一条报一次：队列满通常意味着 DB 已经在挣扎，
// 此时每条一行日志是雪上加霜。
func (a *Async) reportDropped() {
	if n := a.dropped.Swap(0); n > 0 {
		a.logger.Warn("tokenaudit: 队列满，已丢弃审计记录", "dropped", n)
	}
}
