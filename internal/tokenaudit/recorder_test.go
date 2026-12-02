package tokenaudit_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
)

// fakeStore 记下每一批落库调用，并可被指定为恒失败。
type fakeStore struct {
	mu       sync.Mutex
	batches  [][]tokenaudit.Record
	failWith error
	// gate 非 nil 时，每次 BatchInsert 都会先等它放行，用于制造「worker 卡住」的场面。
	gate chan struct{}
	// entered 在每次进入 BatchInsert 时被非阻塞地通知一次，
	// 让测试能确认 worker 真的卡在落库上，而不是靠 sleep 猜。
	entered chan struct{}
}

func (f *fakeStore) BatchInsert(_ context.Context, recs []tokenaudit.Record) error {
	if f.entered != nil {
		select {
		case f.entered <- struct{}{}:
		default:
		}
	}
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	// 必须拷贝：Async.flush 复用底层数组，直接存切片会被下一批覆盖。
	cp := make([]tokenaudit.Record, len(recs))
	copy(cp, recs)
	f.batches = append(f.batches, cp)
	return f.failWith
}

func (f *fakeStore) snapshot() [][]tokenaudit.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]tokenaudit.Record, len(f.batches))
	copy(out, f.batches)
	return out
}

func (f *fakeStore) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, b := range f.batches {
		n += len(b)
	}
	return n
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func rec(caller string) tokenaudit.Record {
	return tokenaudit.Record{
		Caller:      caller,
		CallerKind:  tokenaudit.CallerDownstream,
		TokenKind:   tokenaudit.TokenAuthorizer,
		TargetAppID: "wxtest",
		Action:      tokenaudit.ActionIssue,
	}
}

// waitFor 轮询到 cond 为真，或超时失败。异步管道的断言不能靠固定 sleep。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

// 攒够 BatchSize 应立刻落一批，不必等 ticker。
func TestAsyncFlushesWhenBatchIsFull(t *testing.T) {
	store := &fakeStore{}
	// FlushInterval 拉得很长，确保这一批只可能由「攒满」触发。
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 16, BatchSize: 3, FlushInterval: time.Hour,
	}, quietLogger())
	a.Start()
	defer func() { _ = a.Close(context.Background()) }()

	a.Record(rec("a"))
	a.Record(rec("b"))
	a.Record(rec("c"))

	waitFor(t, "攒满一批后落库", func() bool { return store.total() == 3 })

	batches := store.snapshot()
	if len(batches) != 1 {
		t.Fatalf("应只落 1 批，实际 %d 批", len(batches))
	}
	if got := batches[0][0].Caller; got != "a" {
		t.Fatalf("批内顺序应保持入队顺序，首条 caller = %q", got)
	}
}

// 攒不够批时，ticker 到点也要把零头落掉。
func TestAsyncFlushesOnInterval(t *testing.T) {
	store := &fakeStore{}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 16, BatchSize: 100, FlushInterval: 10 * time.Millisecond,
	}, quietLogger())
	a.Start()
	defer func() { _ = a.Close(context.Background()) }()

	a.Record(rec("a"))

	waitFor(t, "ticker 到点落掉零头", func() bool { return store.total() == 1 })
}

// 空缓冲区时 ticker 不应打 DB —— 否则闲置的服务会按 FlushInterval 无谓地压 DB。
func TestAsyncDoesNotFlushEmptyBuffer(t *testing.T) {
	store := &fakeStore{}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 16, BatchSize: 100, FlushInterval: time.Millisecond,
	}, quietLogger())
	a.Start()
	defer func() { _ = a.Close(context.Background()) }()

	time.Sleep(30 * time.Millisecond)

	if n := len(store.snapshot()); n != 0 {
		t.Fatalf("空缓冲区不应落库，实际落了 %d 批", n)
	}
}

// 队列满时 Record 必须立刻返回并丢弃，绝不阻塞调用方。
func TestAsyncDropsWhenQueueFullAndNeverBlocks(t *testing.T) {
	store := &fakeStore{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 2, BatchSize: 1, FlushInterval: time.Hour,
	}, quietLogger())
	a.Start()

	// 先塞一条把 worker 引到 BatchInsert 上卡住（gate 未放行）。
	a.Record(rec("stuck"))
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("worker 没有进入落库，后续「队列满」的前提不成立")
	}

	// 此后队列最多再吃 QueueSize 条，剩下的必须被丢弃而不是阻塞。
	done := make(chan struct{})
	go func() {
		for i := 0; i < 200; i++ {
			a.Record(rec("flood"))
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("队列满时 Record 阻塞了调用方——这是本组件最不能出现的失败模式")
	}

	close(store.gate)
	_ = a.Close(context.Background())

	// 200 条里绝大多数应被丢弃，落库数远小于 201。
	if store.total() > 50 {
		t.Fatalf("队列满时应大量丢弃，实际落库 %d 条", store.total())
	}
}

// Close 必须把队列里剩下的记录 drain 完并落最后一批。
func TestAsyncCloseDrainsAndFlushes(t *testing.T) {
	store := &fakeStore{}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 64, BatchSize: 100, FlushInterval: time.Hour,
	}, quietLogger())
	a.Start()

	for i := 0; i < 10; i++ {
		a.Record(rec("x"))
	}

	if err := a.Close(context.Background()); err != nil {
		t.Fatalf("Close 应成功，实际 err = %v", err)
	}
	if store.total() != 10 {
		t.Fatalf("Close 应 drain 完并落齐 10 条，实际 %d 条", store.total())
	}
}

// Close 之后再 Record 不应 panic —— 这正是「Close 不关闭 channel」要保住的性质。
func TestRecordAfterCloseDoesNotPanic(t *testing.T) {
	store := &fakeStore{}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 4, BatchSize: 10, FlushInterval: time.Hour,
	}, quietLogger())
	a.Start()

	if err := a.Close(context.Background()); err != nil {
		t.Fatalf("Close 应成功，实际 err = %v", err)
	}
	a.Record(rec("after-close")) // 不 panic 即通过
}

// Close 可以被重复调用（sync.Once 保护 close(done)）。
func TestCloseIsIdempotent(t *testing.T) {
	a := tokenaudit.NewAsync(&fakeStore{}, tokenaudit.Config{
		QueueSize: 4, BatchSize: 10, FlushInterval: time.Hour,
	}, quietLogger())
	a.Start()

	_ = a.Close(context.Background())
	_ = a.Close(context.Background()) // 重复 close(done) 会 panic，不 panic 即通过
}

// ctx 已到期时 Close 不该无限期等待一个卡住的 DB。
func TestCloseRespectsContextDeadline(t *testing.T) {
	store := &fakeStore{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 8, BatchSize: 1, FlushInterval: time.Hour,
	}, quietLogger())
	a.Start()
	a.Record(rec("stuck"))
	select {
	case <-store.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("worker 没有进入落库，Close 超时的前提不成立")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	if err := a.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close 应因 ctx 到期返回 DeadlineExceeded，实际 err = %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Close 等得太久（%v），应在 ctx 到期时立刻返回", elapsed)
	}
	close(store.gate)
}

// 落库失败的那一批必须被丢掉，不能回队列重试 —— 否则 DB 持续故障时会形成正反馈。
func TestFlushFailureDropsBatchInsteadOfRetrying(t *testing.T) {
	store := &fakeStore{failWith: errors.New("db 挂了")}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 16, BatchSize: 2, FlushInterval: time.Hour,
	}, quietLogger())
	a.Start()

	a.Record(rec("a"))
	a.Record(rec("b"))
	waitFor(t, "第一批落库（失败）", func() bool { return len(store.snapshot()) == 1 })

	// 给足时间让「万一有重试」暴露出来。
	time.Sleep(50 * time.Millisecond)
	if n := len(store.snapshot()); n != 1 {
		t.Fatalf("失败的批不应重试，实际落库调用 %d 次", n)
	}

	// 后续记录仍要正常处理，不能因为上一批失败就卡住。
	a.Record(rec("c"))
	a.Record(rec("d"))
	waitFor(t, "失败后仍继续处理新批次", func() bool { return len(store.snapshot()) == 2 })

	_ = a.Close(context.Background())
}

// CreatedAt 为零值时由 Recorder 自己打时间戳，采集点不必各自记得填。
func TestRecordStampsCreatedAtWhenZero(t *testing.T) {
	store := &fakeStore{}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 8, BatchSize: 1, FlushInterval: time.Hour,
	}, quietLogger())
	fixed := time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC)
	a.SetClock(func() time.Time { return fixed })
	a.Start()
	defer func() { _ = a.Close(context.Background()) }()

	a.Record(rec("a"))
	waitFor(t, "落库", func() bool { return store.total() == 1 })

	if got := store.snapshot()[0][0].CreatedAt; !got.Equal(fixed) {
		t.Fatalf("CreatedAt 应由 Recorder 补成 %v，实际 %v", fixed, got)
	}
}

// 采集点已经填了 CreatedAt 的，Recorder 不该覆盖它。
func TestRecordKeepsExplicitCreatedAt(t *testing.T) {
	store := &fakeStore{}
	a := tokenaudit.NewAsync(store, tokenaudit.Config{
		QueueSize: 8, BatchSize: 1, FlushInterval: time.Hour,
	}, quietLogger())
	a.SetClock(func() time.Time { return time.Date(2026, 9, 12, 10, 0, 0, 0, time.UTC) })
	a.Start()
	defer func() { _ = a.Close(context.Background()) }()

	explicit := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	r := rec("a")
	r.CreatedAt = explicit
	a.Record(r)
	waitFor(t, "落库", func() bool { return store.total() == 1 })

	if got := store.snapshot()[0][0].CreatedAt; !got.Equal(explicit) {
		t.Fatalf("显式 CreatedAt 不应被覆盖，期望 %v，实际 %v", explicit, got)
	}
}

// Nop 实现必须什么都不做，且永不 panic。
func TestNopRecorderDoesNothing(t *testing.T) {
	var r tokenaudit.Recorder = tokenaudit.Nop{}
	r.Record(rec("a"))
}
