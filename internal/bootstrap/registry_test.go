package bootstrap_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
)

// fakeLoader 计数 Load 被调用了几次，用于验证 singleflight 与缓存都生效。
type fakeLoader struct {
	mu    sync.Mutex
	calls int
	cred  *config.ComponentConfig
	err   error
}

func (f *fakeLoader) Load(ctx context.Context) (config.ComponentConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return config.ComponentConfig{}, f.err
	}
	return *f.cred, nil
}

func (f *fakeLoader) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func validCred() config.ComponentConfig {
	return config.ComponentConfig{
		AppID:          "wx1234567890abcdef",
		AppSecret:      "s3cr3t",
		Token:          "tok3n",
		EncodingAESKey: "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG", // 43 位
	}
}

func TestComponentsReturnsErrNotInitialized(t *testing.T) {
	reg := bootstrap.NewForTest(&fakeLoader{err: bootstrap.ErrNotInitialized})

	_, err := reg.Components(context.Background())
	if !errors.Is(err, bootstrap.ErrNotInitialized) {
		t.Fatalf("err = %v, want ErrNotInitialized", err)
	}
	if got := reg.ComponentAppID(); got != "" {
		t.Errorf("ComponentAppID() = %q, want 空串", got)
	}
}

// 装配成功后必须缓存住：后续调用不再打 Load。
func TestComponentsCachesAfterFirstAssembly(t *testing.T) {
	cred := validCred()
	loader := &fakeLoader{cred: &cred}
	reg := bootstrap.NewForTest(loader)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		if _, err := reg.Components(ctx); err != nil {
			t.Fatalf("第 %d 次 Components() error = %v", i, err)
		}
	}
	if loader.count() != 1 {
		t.Errorf("Load 被调用 %d 次，want 1", loader.count())
	}
	if got := reg.ComponentAppID(); got != cred.AppID {
		t.Errorf("ComponentAppID() = %q, want %q", got, cred.AppID)
	}
}

// 并发首次调用只能装配一次 —— singleflight 的意义所在。
func TestComponentsAssemblesOnceUnderConcurrency(t *testing.T) {
	cred := validCred()
	loader := &fakeLoader{cred: &cred}
	reg := bootstrap.NewForTest(loader)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := reg.Components(context.Background()); err != nil {
				t.Errorf("Components() error = %v", err)
			}
		}()
	}
	wg.Wait()

	if loader.count() != 1 {
		t.Errorf("Load 被调用 %d 次，want 1", loader.count())
	}
}

// 未初始化状态下反复请求，每次都要重新问一遍库 —— 别的实例可能刚完成 setup。
func TestComponentsRetriesWhileUninitialized(t *testing.T) {
	loader := &fakeLoader{err: bootstrap.ErrNotInitialized}
	reg := bootstrap.NewForTest(loader)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if _, err := reg.Components(ctx); !errors.Is(err, bootstrap.ErrNotInitialized) {
			t.Fatalf("第 %d 次 err = %v, want ErrNotInitialized", i, err)
		}
	}
	if loader.count() != 3 {
		t.Errorf("Load 被调用 %d 次，want 3（未初始化时不缓存否定结果）", loader.count())
	}
}

// 凭据非法（EncodingAESKey 长度不对）必须报错而不是装出半残组件。
func TestAssembleRejectsInvalidCredentials(t *testing.T) {
	reg := bootstrap.NewForTest(&fakeLoader{err: bootstrap.ErrNotInitialized})

	bad := validCred()
	bad.EncodingAESKey = "too-short"
	if _, err := reg.Assemble(context.Background(), bad); err == nil {
		t.Fatal("Assemble() error = nil, want non-nil")
	}
	if _, err := reg.Components(context.Background()); !errors.Is(err, bootstrap.ErrNotInitialized) {
		t.Fatal("装配失败后不应留下任何组件")
	}
}

// blockingLoader 在 Load 被调用时阻塞，直到测试放行——用于制造
// 「Components 正在读库、尚未返回」的窗口，好观察 Assemble 在这个窗口内的行为。
type blockingLoader struct {
	started chan struct{}
	release chan struct{}

	err error
}

func (b *blockingLoader) Load(ctx context.Context) (config.ComponentConfig, error) {
	close(b.started)
	<-b.release
	return config.ComponentConfig{}, b.err
}

// TestAssembleExecutesWhileComponentsInFlight 是本次修复的核心回归护栏。
//
// 复现缺陷 1 的时序：setup.Complete 会先调 Assemble(ctx, cred) 再写库，
// 与此同时 /setup/status 轮询触发的 Components(ctx) 正卡在读库上（即将
// 返回 ErrNotInitialized）。若两条路径共用 singleflight key，Assemble
// 会在完全没碰过 cred 的情况下搭车拿到 ErrNotInitialized。
//
// 断言：Assemble 在 Components 仍卡在 Load 里的时候依然真正执行了自己的
// 函数体并成功返回，不受那次「即将失败」的读库牵连。
func TestAssembleExecutesWhileComponentsInFlight(t *testing.T) {
	loader := &blockingLoader{
		started: make(chan struct{}),
		release: make(chan struct{}),
		err:     bootstrap.ErrNotInitialized,
	}
	reg := bootstrap.NewForTest(loader)
	ctx := context.Background()

	componentsErr := make(chan error, 1)
	go func() {
		_, err := reg.Components(ctx)
		componentsErr <- err
	}()

	// 等 Components() 真正进了 Load、卡住——此时 singleflight 里已经登记了
	// 一次「飞行中」的调用，之后不管 Assemble 的 goroutine 何时被调度，
	// 只要 release 还没关闭，它看到的都必然是「仍在飞行」。
	select {
	case <-loader.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Components() 没有在 5s 内进入 Load —— 测试自身有问题")
	}

	// aboutToCallAssemble 在 Assemble 的 goroutine 里、真正调用 Assemble 前
	// 的最后一行关闭：main goroutine 收到它之后才关 release。
	// 这保证「关 release」发生在「Assemble 已经在执行」之后——不管 Assemble
	// 是否与 Components 共用 singleflight key，此刻那把 key 必然仍在飞行中：
	// release 没关，Components 那次 Load 就还没返回，登记就还没被撤销。
	aboutToCallAssemble := make(chan struct{})
	assembleErr := make(chan error, 1)
	go func() {
		close(aboutToCallAssemble)
		_, err := reg.Assemble(ctx, validCred())
		assembleErr <- err
	}()
	<-aboutToCallAssemble

	// 放行卡住的 Load，让 Components() 那一支收尾（避免 goroutine 泄漏），
	// 同时让 Assemble（如果确实与它共用 key）也能拿到结果。
	close(loader.release)

	select {
	case err := <-assembleErr:
		if err != nil {
			t.Errorf("Assemble() 在 Components 飞行期间 error = %v, want nil —— "+
				"这说明 Assemble 搭车拿到了 Components 那次读库的结果，而不是执行了自己的函数体", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Assemble() 没有在 5s 内返回")
	}

	if !reg.Initialized() {
		t.Error("Assemble 成功后 Initialized() = false, want true")
	}

	select {
	case <-componentsErr: //nolint:errcheck // 这里只验证 Components() 能收尾，返回值由别的用例断言
	case <-time.After(5 * time.Second):
		t.Fatal("Components() 没有在 5s 内收尾")
	}
}

// TestAssembleSucceedsAndCaches 补 Assemble 成功路径的覆盖：此前只测了失败分支。
func TestAssembleSucceedsAndCaches(t *testing.T) {
	// loader 恒返回 ErrNotInitialized：如果 Components() 之后误触发了读库，
	// 会立刻在这条测试里暴露出来。
	loader := &fakeLoader{err: bootstrap.ErrNotInitialized}
	reg := bootstrap.NewForTest(loader)
	ctx := context.Background()

	got, err := reg.Assemble(ctx, validCred())
	if err != nil {
		t.Fatalf("Assemble() error = %v", err)
	}
	if got == nil || got.Pipeline == nil {
		t.Fatal("Assemble() 返回的 Components.Pipeline 为 nil")
	}
	if !reg.Initialized() {
		t.Error("Assemble 成功后 Initialized() = false, want true")
	}

	callsBefore := loader.count()
	c2, err := reg.Components(ctx)
	if err != nil {
		t.Fatalf("Components() error = %v", err)
	}
	if c2.Pipeline == nil {
		t.Error("Components() 返回的 Components.Pipeline 为 nil")
	}
	if got := loader.count(); got != callsBefore {
		t.Errorf("Components() 命中缓存后又调了 Load：调用次数从 %d 变为 %d", callsBefore, got)
	}
}
