package setup_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/setup"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/systemconfig"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestGenerateTokenIsHexAndUnique(t *testing.T) {
	a, err := setup.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken() error = %v", err)
	}
	if len(a) != 64 {
		t.Errorf("len = %d, want 64（32 字节 hex）", len(a))
	}
	if strings.Trim(a, "0123456789abcdef") != "" {
		t.Errorf("token = %q, 含非 hex 字符", a)
	}
	b, _ := setup.GenerateToken()
	if a == b {
		t.Fatal("两次生成的 token 相同")
	}
}

func TestWriteAndRemoveTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "initial-setup-token")

	if err := setup.WriteTokenFile(path, "deadbeef"); err != nil {
		t.Fatalf("WriteTokenFile() error = %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat() error = %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("权限 = %04o, want 0600", perm)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "deadbeef" {
		t.Errorf("内容 = %q, want %q", data, "deadbeef")
	}

	if err := setup.RemoveTokenFile(path); err != nil {
		t.Fatalf("RemoveTokenFile() error = %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("文件仍存在")
	}
	// 重复删除必须幂等：Complete 可能在文件已被人工删掉后才跑。
	if err := setup.RemoveTokenFile(path); err != nil {
		t.Errorf("重复 RemoveTokenFile() error = %v, want nil", err)
	}
}

func TestTokenMatchesUsesHashComparison(t *testing.T) {
	tok, _ := setup.GenerateToken()
	digest := setup.HashToken(tok)

	if !setup.TokenMatches(digest, tok) {
		t.Error("正确 token 未通过校验")
	}
	if setup.TokenMatches(digest, tok[:len(tok)-1]+"0") {
		t.Error("错误 token 通过了校验")
	}
	if setup.TokenMatches(digest, "") {
		t.Error("空 token 通过了校验")
	}
	if digest == tok {
		t.Error("HashToken 返回了原值，未做摘要")
	}
}

// ---------------------------------------------------------------------------
// 测试替身
// ---------------------------------------------------------------------------

// callLog 记录跨 fake 的调用顺序，供断言相对次序——比断言 mock 的期望调用更贴近
// 真实行为：它记的是「谁真的被调用了、按什么次序」，而不是「我们期望谁被调用」。
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *callLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, name)
}

func (l *callLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

// indexOf 返回 name 在 calls 里第一次出现的下标，不存在返回 -1。
func indexOf(calls []string, name string) int {
	for i, c := range calls {
		if c == name {
			return i
		}
	}
	return -1
}

// fakeCredLoader 结构性满足 bootstrap 包内未导出的 credLoader 接口
// （只需要 Load(ctx) (config.ComponentConfig, error) 这一个方法），
// 用于 bootstrap.NewForTest 构造不碰真实 DB 的 Registry。
type fakeCredLoader struct {
	mu   sync.Mutex
	err  error
	cred config.ComponentConfig
}

func (f *fakeCredLoader) Load(_ context.Context) (config.ComponentConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return config.ComponentConfig{}, f.err
	}
	return f.cred, nil
}

// fakeSysConfigStore 实现 systemconfig.Store。
type fakeSysConfigStore struct {
	mu  sync.Mutex
	row *systemconfig.Row

	createErr error
	saveErr   error
	// onWrite 在写入真正落库之前调用，用于抓取「这一刻外部世界长什么样」——
	// 比如此刻 Registry 是否已经被装配。这是不依赖断言 mock、
	// 而是抓取真实运行时状态来验证调用顺序的手段。
	onWrite func()

	log *callLog
}

func (f *fakeSysConfigStore) Get(_ context.Context) (*systemconfig.Row, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.row == nil {
		return nil, systemconfig.ErrNotInitialized
	}
	cp := *f.row
	return &cp, nil
}

// Create 复刻真实仓储的 insert-only 语义：已经有一行就是撞了
// uk_system_config_singleton，返回 ErrAlreadyInitialized，**不回查转 UPDATE**。
func (f *fakeSysConfigStore) Create(_ context.Context, r *systemconfig.Row) error {
	if f.log != nil {
		f.log.add("sysCreate")
	}
	if f.onWrite != nil {
		f.onWrite()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return f.createErr
	}
	if f.row != nil {
		return systemconfig.ErrAlreadyInitialized
	}
	cp := *r
	f.row = &cp
	return nil
}

func (f *fakeSysConfigStore) Save(_ context.Context, r *systemconfig.Row) error {
	if f.log != nil {
		f.log.add("sysSave")
	}
	if f.onWrite != nil {
		f.onWrite()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	cp := *r
	f.row = &cp
	return nil
}

// fakeUserStore 实现 setup.UserStore，内存维护「按用户名」的账号表。
type fakeUserStore struct {
	mu     sync.Mutex
	nextID int64
	users  map[string]*adminuser.User

	createErr error
	getErr    error
	updateErr error

	log *callLog
}

// seedExisting 预置一个「已经建过」的管理员账号，绕开 Create——
// 用于模拟重跑 setup 时账号已存在的场景。
func (f *fakeUserStore) seedExisting(username, passwordHash string) *adminuser.User {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	u := &adminuser.User{ID: f.nextID, Username: username, PasswordHash: passwordHash}
	f.users[username] = u
	return u
}

func (f *fakeUserStore) Create(_ context.Context, username, hash string) (*adminuser.User, error) {
	if f.log != nil {
		f.log.add("create")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return nil, f.createErr
	}
	if _, ok := f.users[username]; ok {
		return nil, adminuser.ErrUserExists
	}
	f.nextID++
	u := &adminuser.User{ID: f.nextID, Username: username, PasswordHash: hash}
	f.users[username] = u
	cp := *u
	return &cp, nil
}

func (f *fakeUserStore) GetByUsername(_ context.Context, username string) (*adminuser.User, error) {
	if f.log != nil {
		f.log.add("get")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.getErr != nil {
		return nil, f.getErr
	}
	u, ok := f.users[username]
	if !ok {
		return nil, adminuser.ErrNotFound
	}
	cp := *u
	return &cp, nil
}

func (f *fakeUserStore) UpdatePassword(_ context.Context, id int64, hash string) error {
	if f.log != nil {
		f.log.add("updatePassword")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.updateErr != nil {
		return f.updateErr
	}
	for _, u := range f.users {
		if u.ID == id {
			u.PasswordHash = hash
			return nil
		}
	}
	return adminuser.ErrNotFound
}

// ---------------------------------------------------------------------------
// 构造 helper
// ---------------------------------------------------------------------------

func newBox(t *testing.T) *secretbox.Box {
	t.Helper()
	b, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatalf("secretbox.New() error = %v", err)
	}
	return b
}

func validCred() config.ComponentConfig {
	return config.ComponentConfig{
		AppID:          "wx1234567890abcdef",
		AppSecret:      "s3cr3t",
		Token:          "tok3n",
		EncodingAESKey: strings.Repeat("a", 43), // 43 位，wxcrypto.New 要求的长度
	}
}

// invalidCred 的 EncodingAESKey 长度不对，wxcrypto.New（进而 Registry.build/Validate）会拒绝。
func invalidCred() config.ComponentConfig {
	c := validCred()
	c.EncodingAESKey = "too-short"
	return c
}

const testPassword = "SuperSecret123!"

// newLoggerBuf 构造一个把日志写进内存 buffer 的 logger，供后续断言日志内容
// （尤其是「候选 token 绝不能出现在日志里」这条安全断言）。
func newLoggerBuf() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, nil)), &buf
}

// extractPublishedToken 从 Prepare() 写的日志里摘出 `INITIAL SETUP TOKEN: <token>` 那行的 token。
func extractPublishedToken(t *testing.T, logs string) string {
	t.Helper()
	const marker = "INITIAL SETUP TOKEN: "
	idx := strings.Index(logs, marker)
	if idx < 0 {
		t.Fatalf("日志里没有找到 %q 行；日志内容:\n%s", marker, logs)
	}
	rest := logs[idx+len(marker):]
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[:nl]
	}
	// slog 的 TextHandler 因为 msg 里含空格/冒号会给整条 msg 加引号包裹，
	// 这里把可能残留的收尾引号一并去掉，只留 token 本身。
	return strings.TrimSuffix(strings.TrimSpace(rest), `"`)
}

// testService 是一整套可注入 fake 的 Service 依赖，供各测试按需覆写字段后再构造 Service。
type testService struct {
	t *testing.T

	sysStore  *fakeSysConfigStore
	users     *fakeUserStore
	loader    *fakeCredLoader
	registry  *bootstrap.Registry
	mc        cache.Cache
	logger    *slog.Logger
	logBuf    *bytes.Buffer
	tokenFile string
	log       *callLog
}

// newTestService 构造一套开箱可用的依赖：Registry 未初始化（loader 返回
// ErrNotInitialized）、系统配置与用户表均为空、MC 为进程内缓存。
func newTestService(t *testing.T) *testService {
	t.Helper()
	log := &callLog{}
	loader := &fakeCredLoader{err: bootstrap.ErrNotInitialized}
	sysStore := &fakeSysConfigStore{log: log}
	users := &fakeUserStore{users: make(map[string]*adminuser.User), log: log}
	logger, buf := newLoggerBuf()

	return &testService{
		t:         t,
		sysStore:  sysStore,
		users:     users,
		loader:    loader,
		registry:  bootstrap.NewForTest(loader),
		mc:        cache.NewLocal(),
		logger:    logger,
		logBuf:    buf,
		tokenFile: filepath.Join(t.TempDir(), "initial-setup-token"),
		log:       log,
	}
}

func (ts *testService) service() *setup.Service {
	return setup.NewService(setup.Deps{
		SysConfig: systemconfig.NewService(ts.sysStore, newBox(ts.t)),
		Users:     ts.users,
		Registry:  ts.registry,
		MC:        ts.mc,
		Logger:    ts.logger,
		TokenFile: ts.tokenFile,
	})
}

// TestCompleteSaveFailureLeavesRegistryUninitialized 是本次修复的回归护栏。
//
// 缺陷：旧实现先 Assemble（会 r.cur.Store）再写库。若写库失败，Registry.cur
// 已经被 Store，Initialized() 返回 true——进程卡在「内存已初始化、库里空白」，
// 只能重启才能恢复。修复后 Validate 只 build 不 Store，真正的 Assemble 挪到
// 写库成功之后，所以写库失败时 Registry 必须仍是未初始化状态。
func TestCompleteSaveFailureLeavesRegistryUninitialized(t *testing.T) {
	ts := newTestService(t)
	ts.sysStore.createErr = errors.New("db 打嗝")
	svc := ts.service()

	err := svc.Complete(context.Background(), setup.CompleteInput{
		Username: "admin",
		Password: testPassword,
		Cred:     validCred(),
	})
	if err == nil {
		t.Fatal("Complete() error = nil, want non-nil（Save 失败应当上抛）")
	}
	if ts.registry.Initialized() {
		t.Fatal("Save 失败后 Registry.Initialized() = true，want false —— " +
			"这正是本次要修的缺陷：进程会卡在「内存已初始化、库里空白」，只能重启才能恢复")
	}
}

// TestCompleteOrdersValidateSaveAssemble 验证 Complete 的顺序契约：
// Validate → 建管理员 → 写库 → Assemble。
//
// 两条断言都不是"断言 mock 的期望调用"：
//   - Validate 失败那条抓的是「谁真的被调用了」（调用序列本身）
//   - 写库先于 Assemble 那条是在写库执行期间抓 Registry 的真实状态
func TestCompleteOrdersValidateSaveAssemble(t *testing.T) {
	// [重要] Validate 失败时**连管理员都不该建**。
	//
	// 旧实现是「建管理员 → Validate」，凭据填错时账号已经落库了；换个用户名重试
	// 就再留一个。admin_user 既没有"只允许一行"的约束，也没有删除端点 ——
	// 这些多出来的账号是清不掉的有效登录凭据。
	t.Run("Validate失败时管理员与写库都不发生", func(t *testing.T) {
		ts := newTestService(t)
		svc := ts.service()

		err := svc.Complete(context.Background(), setup.CompleteInput{
			Username: "admin",
			Password: testPassword,
			Cred:     invalidCred(),
		})
		if err == nil {
			t.Fatal("Complete() error = nil, want non-nil（凭据非法应当上抛）")
		}
		calls := ts.log.snapshot()
		if idx := indexOf(calls, "create"); idx >= 0 {
			t.Fatalf("Validate 失败后仍建了管理员账号，调用序列 = %v —— "+
				"账号没有删除端点，留下的就是清不掉的有效登录凭据", calls)
		}
		if idx := indexOf(calls, "sysCreate"); idx >= 0 {
			t.Fatalf("Validate 失败后仍写了 system_config，调用序列 = %v", calls)
		}
		if ts.registry.Initialized() {
			t.Error("Validate 失败后 Registry 不应被装配")
		}
	})

	t.Run("写库真正执行时Assemble尚未发生", func(t *testing.T) {
		ts := newTestService(t)
		var initializedDuringWrite bool
		ts.sysStore.onWrite = func() {
			initializedDuringWrite = ts.registry.Initialized()
		}
		svc := ts.service()

		if err := svc.Complete(context.Background(), setup.CompleteInput{
			Username: "admin",
			Password: testPassword,
			Cred:     validCred(),
		}); err != nil {
			t.Fatalf("Complete() error = %v", err)
		}

		if initializedDuringWrite {
			t.Error("写库执行期间 Registry 已经 Initialized() = true —— " +
				"说明 Assemble 抢在写库之前跑了，顺序契约被破坏")
		}
		if !ts.registry.Initialized() {
			t.Error("Complete 成功后 Registry.Initialized() = false, want true")
		}

		calls := ts.log.snapshot()
		createIdx, writeIdx := indexOf(calls, "create"), indexOf(calls, "sysCreate")
		if createIdx < 0 || writeIdx < 0 || createIdx > writeIdx {
			t.Errorf("调用序列 = %v, want create 先于 sysCreate", calls)
		}
	})
}

// TestCompleteLosesToConcurrentInitializer 钉死「谁先初始化」由数据库唯一键裁决。
//
// 缺陷：Complete 开头的 Initialized() 守卫是非原子读，而旧的写入路径（Save）是
// 无条件覆盖写。两个实例并发走完向导会交错成 Save(A) → Save(B) → Assemble(B)
// → Assemble(A)：该实例库里是 B、内存跑 A，且 cur != nil 之后永不自愈，只能重启。
//
// 这里用共享同一个 store 的两个 Service 复现：B 自己的 Registry 仍认为未初始化
// （它的 loader 还没读到 A 写的行），所以守卫必然放行 —— 真正拦住 B 的只能是
// SysConfig.Init 的 insert-only 写入撞上 uk_system_config_singleton。
func TestCompleteLosesToConcurrentInitializer(t *testing.T) {
	shared := &fakeSysConfigStore{}

	tsA := newTestService(t)
	tsA.sysStore = shared
	if err := tsA.service().Complete(context.Background(), setup.CompleteInput{
		Username: "admin", Password: testPassword, Cred: validCred(),
	}); err != nil {
		t.Fatalf("实例 A Complete() error = %v", err)
	}

	tsB := newTestService(t)
	tsB.sysStore = shared
	if tsB.registry.Initialized() {
		t.Fatal("实例 B 的 Registry 已装配，测试前提不成立（守卫会提前短路）")
	}

	err := tsB.service().Complete(context.Background(), setup.CompleteInput{
		Username: "admin-b", Password: testPassword, Cred: validCred(),
	})
	if !errors.Is(err, setup.ErrAlreadyInitialized) {
		t.Fatalf("实例 B Complete() error = %v, want ErrAlreadyInitialized", err)
	}
	if tsB.registry.Initialized() {
		t.Error("实例 B 输掉了写库却仍装配了自己的凭据 —— 「库里 A、内存 B」正是要修的状态")
	}
	if shared.row.ComponentAppID != validCred().AppID {
		t.Errorf("库里的 component_appid = %q，先到者的配置被覆盖了", shared.row.ComponentAppID)
	}
}

// TestPrepareUninitializedPublishesToken 覆盖 Prepare 的「未初始化」分支：
// 应当公布 token（落盘 + 日志）并返回 nil，让服务照常监听端口。
func TestPrepareUninitializedPublishesToken(t *testing.T) {
	ts := newTestService(t)
	svc := ts.service()

	if err := svc.Prepare(context.Background()); err != nil {
		t.Fatalf("Prepare() error = %v, want nil", err)
	}

	logs := ts.logBuf.String()
	if !strings.Contains(logs, "INITIAL SETUP TOKEN:") {
		t.Errorf("日志里没有公布 INITIAL SETUP TOKEN，日志内容:\n%s", logs)
	}
	data, err := os.ReadFile(ts.tokenFile)
	if err != nil {
		t.Fatalf("token 文件未写入: %v", err)
	}
	if len(data) != 64 {
		t.Errorf("token 文件内容长度 = %d, want 64", len(data))
	}
}

// TestPrepareAssembleFailureReturnsError 覆盖 Prepare 的「已初始化但装配失败」分支
// ——典型场景是主密钥被换、密文解不开。这种情况必须让进程启动失败，
// 不能静默降级成未初始化（否则运维会误以为要重走 setup，把好数据覆盖掉）。
func TestPrepareAssembleFailureReturnsError(t *testing.T) {
	ts := newTestService(t)
	ts.loader.err = errors.New("主密钥不对，解密失败")
	svc := ts.service()

	err := svc.Prepare(context.Background())
	if err == nil {
		t.Fatal("Prepare() error = nil, want non-nil（装配已初始化系统失败应当让进程启动失败）")
	}
	if errors.Is(err, bootstrap.ErrNotInitialized) {
		t.Error("err 被误判为 ErrNotInitialized，真实原因是装配失败")
	}
}

// TestUnlockFourPaths 覆盖 Unlock 的四条路径，并附带一条安全断言：
// 校验失败时，捕获的日志缓冲区里不得出现候选 token。
func TestUnlockFourPaths(t *testing.T) {
	t.Run("已初始化时拒绝", func(t *testing.T) {
		ts := newTestService(t)
		if _, err := ts.registry.Assemble(context.Background(), validCred()); err != nil {
			t.Fatalf("Assemble() error = %v", err)
		}
		svc := ts.service()

		err := svc.Unlock(context.Background(), "无所谓什么值")
		if !errors.Is(err, setup.ErrAlreadyInitialized) {
			t.Errorf("err = %v, want ErrAlreadyInitialized", err)
		}
	})

	t.Run("缓存无token时拒绝", func(t *testing.T) {
		ts := newTestService(t)
		svc := ts.service()

		candidate := "从未公布过的候选token"
		err := svc.Unlock(context.Background(), candidate)
		if !errors.Is(err, setup.ErrBadSetupToken) {
			t.Errorf("err = %v, want ErrBadSetupToken", err)
		}
		if strings.Contains(ts.logBuf.String(), candidate) {
			t.Error("失败的候选 token 出现在了日志里")
		}
	})

	t.Run("token不对时拒绝", func(t *testing.T) {
		ts := newTestService(t)
		svc := ts.service()
		if err := svc.Prepare(context.Background()); err != nil {
			t.Fatalf("Prepare() error = %v", err)
		}
		real := extractPublishedToken(t, ts.logBuf.String())
		// 末位在 "0"/"1" 之间对调，而不是固定改成 "0"：token 是 64 位 hex，
		// 真实值有 1/16 的概率本就以 "0" 结尾，固定写法会让本用例随机自失败。
		wrong := real[:len(real)-1] + "1"
		if strings.HasSuffix(real, "1") {
			wrong = real[:len(real)-1] + "0"
		}
		if wrong == real {
			t.Fatal("构造的错误 token 与真实 token 相同，测试自身有问题")
		}

		err := svc.Unlock(context.Background(), wrong)
		if !errors.Is(err, setup.ErrBadSetupToken) {
			t.Errorf("err = %v, want ErrBadSetupToken", err)
		}
		if strings.Contains(ts.logBuf.String(), wrong) {
			t.Error("失败的候选 token 出现在了日志里")
		}
	})

	t.Run("token正确时放行", func(t *testing.T) {
		ts := newTestService(t)
		svc := ts.service()
		if err := svc.Prepare(context.Background()); err != nil {
			t.Fatalf("Prepare() error = %v", err)
		}
		real := extractPublishedToken(t, ts.logBuf.String())

		if err := svc.Unlock(context.Background(), real); err != nil {
			t.Errorf("Unlock() error = %v, want nil", err)
		}
	})
}

// TestPrepareMultiInstanceSecondInstanceSkipsPublish 验证多实例语义：
// 已经有实例公布了 token（通过共享的 MC 观测到），后到的实例不应重复公布——
// 不写自己的 token 文件、日志里也不出现 INITIAL SETUP TOKEN 行。
//
// 用两个真实 Service（共享同一个 cache.Cache）先后调 Prepare 来复现，而不是
// 硬编码缓存键名——这样测的是两个实例之间真实交互出来的行为。
func TestPrepareMultiInstanceSecondInstanceSkipsPublish(t *testing.T) {
	mc := cache.NewLocal()

	// 实例 A：抢到发布权。
	tsA := newTestService(t)
	tsA.mc = mc
	svcA := tsA.service()
	if err := svcA.Prepare(context.Background()); err != nil {
		t.Fatalf("实例 A Prepare() error = %v", err)
	}
	if !strings.Contains(tsA.logBuf.String(), "INITIAL SETUP TOKEN:") {
		t.Fatal("实例 A 未公布 token，测试前提不成立")
	}

	// 实例 B：共享同一个 MC，但 Registry / 日志各自独立，token 文件路径也不同。
	tsB := newTestService(t)
	tsB.mc = mc
	svcB := tsB.service()
	if err := svcB.Prepare(context.Background()); err != nil {
		t.Fatalf("实例 B Prepare() error = %v", err)
	}

	if strings.Contains(tsB.logBuf.String(), "INITIAL SETUP TOKEN:") {
		t.Errorf("实例 B 不应重复公布 token，日志内容:\n%s", tsB.logBuf.String())
	}
	if _, err := os.Stat(tsB.tokenFile); !os.IsNotExist(err) {
		t.Errorf("实例 B 不应写自己的 token 文件，Stat() err = %v", err)
	}
}

// TestPublishedTokenFileMatchesLoggedToken 验证 token 交付一致性：
// 写进文件的内容必须与日志里 `INITIAL SETUP TOKEN:` 那行的 token 完全相同——
// 两条交付渠道任何一条对不上，都会让人拿着「正确」的 token 却解不开锁。
func TestPublishedTokenFileMatchesLoggedToken(t *testing.T) {
	ts := newTestService(t)
	svc := ts.service()

	if err := svc.Prepare(context.Background()); err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}

	fromLog := extractPublishedToken(t, ts.logBuf.String())
	data, err := os.ReadFile(ts.tokenFile)
	if err != nil {
		t.Fatalf("token 文件未写入: %v", err)
	}
	if string(data) != fromLog {
		t.Errorf("文件内容 = %q, 日志里的 token = %q，两者不一致", data, fromLog)
	}
}

// TestUpsertAdminRetriesOnExistingUser 覆盖 upsertAdmin 的重跑路径：
// Create 返回 adminuser.ErrUserExists 时，应转而 GetByUsername + UpdatePassword，
// 而不是把「账号已存在」当错误上抛——这是「重跑 setup 覆盖密码」场景的核心行为。
func TestUpsertAdminRetriesOnExistingUser(t *testing.T) {
	ts := newTestService(t)
	existing := ts.users.seedExisting("admin", "旧的哈希值占位")
	svc := ts.service()

	if err := svc.Complete(context.Background(), setup.CompleteInput{
		Username: "admin",
		Password: testPassword,
		Cred:     validCred(),
	}); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}

	calls := ts.log.snapshot()
	createIdx, getIdx, updateIdx := indexOf(calls, "create"), indexOf(calls, "get"), indexOf(calls, "updatePassword")
	if createIdx < 0 || getIdx < 0 || updateIdx < 0 || createIdx >= getIdx || getIdx >= updateIdx {
		t.Fatalf("调用序列 = %v, want create → get → updatePassword", calls)
	}

	updated, err := ts.users.GetByUsername(context.Background(), "admin")
	if err != nil {
		t.Fatalf("GetByUsername() error = %v", err)
	}
	if updated.ID != existing.ID {
		t.Errorf("UpdatePassword 修改了错误的账号：ID = %d, want %d", updated.ID, existing.ID)
	}
	if err := adminuser.VerifyPassword(updated.PasswordHash, testPassword); err != nil {
		t.Error("重跑后的密码未能用新密码验证通过")
	}
}
