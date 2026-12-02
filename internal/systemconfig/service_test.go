package systemconfig_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/systemconfig"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

// fakeStore 是 systemconfig.Store 的内存实现。
type fakeStore struct {
	row     *systemconfig.Row
	saveErr error
}

func (f *fakeStore) Get(ctx context.Context) (*systemconfig.Row, error) {
	if f.row == nil {
		return nil, systemconfig.ErrNotInitialized
	}
	return f.row, nil
}

// Create 复刻真实仓储的 insert-only 语义：已经有一行就是撞了唯一键，
// 返回 ErrAlreadyInitialized 而**不**回查转 UPDATE。
func (f *fakeStore) Create(ctx context.Context, r *systemconfig.Row) error {
	if f.row != nil {
		return systemconfig.ErrAlreadyInitialized
	}
	cp := *r
	f.row = &cp
	return nil
}

func (f *fakeStore) Save(ctx context.Context, r *systemconfig.Row) error {
	if f.saveErr != nil {
		return f.saveErr
	}
	cp := *r
	f.row = &cp
	return nil
}

func newBox(t *testing.T) *secretbox.Box {
	t.Helper()
	b, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatalf("secretbox.New() error = %v", err)
	}
	return b
}

func testCred() config.ComponentConfig {
	return config.ComponentConfig{
		AppID:          "wx1234567890abcdef",
		AppSecret:      "s3cr3t-value",
		Token:          "tok3n",
		EncodingAESKey: strings.Repeat("a", 43),
	}
}

func TestSaveThenLoadRoundTrip(t *testing.T) {
	store := &fakeStore{}
	svc := systemconfig.NewService(store, newBox(t))
	ctx := context.Background()

	want := testCred()
	if err := svc.Save(ctx, want); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	got, initAt, err := svc.Load(ctx)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got != want {
		t.Errorf("Load() = %+v, want %+v", got, want)
	}
	if initAt.IsZero() {
		t.Error("initialized_at 为零值，Save 应当盖上初始化时间")
	}
}

// 密钥必须真的加密落库：库里出现明文就是 bug。
func TestSaveStoresCiphertextNotPlaintext(t *testing.T) {
	store := &fakeStore{}
	svc := systemconfig.NewService(store, newBox(t))
	cred := testCred()

	if err := svc.Save(context.Background(), cred); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	if store.row.ComponentAppID != cred.AppID {
		t.Errorf("ComponentAppID = %q, want 明文 %q", store.row.ComponentAppID, cred.AppID)
	}
	for name, enc := range map[string]string{
		"app_secret_enc":       store.row.AppSecretEnc,
		"token_enc":            store.row.TokenEnc,
		"encoding_aes_key_enc": store.row.EncodingAESKeyEnc,
	} {
		if enc == "" {
			t.Errorf("%s 为空", name)
		}
		for _, plain := range []string{cred.AppSecret, cred.Token, cred.EncodingAESKey} {
			if strings.Contains(enc, plain) {
				t.Errorf("%s 含明文片段 %q", name, plain)
			}
		}
	}
}

func TestLoadUninitialized(t *testing.T) {
	svc := systemconfig.NewService(&fakeStore{}, newBox(t))

	if _, _, err := svc.Load(context.Background()); !errors.Is(err, systemconfig.ErrNotInitialized) {
		t.Fatalf("err = %v, want ErrNotInitialized", err)
	}
}

// 换了主密钥必须报错，而不是静默当成未初始化——后者会诱使运维重走 setup 覆盖好数据。
func TestLoadWithWrongMasterKeyFails(t *testing.T) {
	store := &fakeStore{}
	if err := systemconfig.NewService(store, newBox(t)).Save(context.Background(), testCred()); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	other, _ := secretbox.New(strings.Repeat("cd", 32))
	_, _, err := systemconfig.NewService(store, other).Load(context.Background())
	if err == nil {
		t.Fatal("Load() error = nil, want non-nil")
	}
	if errors.Is(err, systemconfig.ErrNotInitialized) {
		t.Fatal("主密钥错误被误判为未初始化")
	}
	if !errors.Is(err, secretbox.ErrDecrypt) {
		t.Fatalf("err = %v, want wrapped ErrDecrypt", err)
	}
}

// Init 是 insert-only 的初始化路径：第二次必须撞唯一键返回 ErrAlreadyInitialized，
// 且**不得覆盖**先到者已经写进去的配置。
//
// 这是「谁先初始化」的唯一裁判 —— 进程内的 Initialized() 读判断在多实例下不成立。
func TestInitIsInsertOnly(t *testing.T) {
	store := &fakeStore{}
	svc := systemconfig.NewService(store, newBox(t))
	ctx := context.Background()

	first := testCred()
	if err := svc.Init(ctx, first); err != nil {
		t.Fatalf("首次 Init() error = %v", err)
	}

	second := testCred()
	second.AppID = "wxOTHERAPPID000000"
	err := svc.Init(ctx, second)
	if !errors.Is(err, systemconfig.ErrAlreadyInitialized) {
		t.Fatalf("二次 Init() error = %v, want ErrAlreadyInitialized", err)
	}
	if store.row.ComponentAppID != first.AppID {
		t.Errorf("component_appid = %q, want %q —— 二次 Init 覆盖了先到者的配置",
			store.row.ComponentAppID, first.AppID)
	}
}

// Init 与 Save 共用同一套加密，往返必须等价 —— 分成两条写路径不等于分成两种存储格式。
func TestInitThenLoadRoundTrip(t *testing.T) {
	store := &fakeStore{}
	svc := systemconfig.NewService(store, newBox(t))
	ctx := context.Background()

	want := testCred()
	if err := svc.Init(ctx, want); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	got, initAt, err := svc.Load(ctx)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got != want {
		t.Errorf("Load() = %+v, want %+v", got, want)
	}
	if initAt.IsZero() {
		t.Error("initialized_at 为零值，Init 应当盖上初始化时间")
	}
	if strings.Contains(store.row.AppSecretEnc, want.AppSecret) {
		t.Error("app_secret_enc 含明文")
	}
}

// Save 保留的是「覆盖写」语义（将来的改凭据端点要用）：已有行时它必须成功覆盖，
// 而不是像 Init 那样报 ErrAlreadyInitialized。两者刻意不同，不要合并。
func TestSaveOverwritesExistingRow(t *testing.T) {
	store := &fakeStore{}
	svc := systemconfig.NewService(store, newBox(t))
	ctx := context.Background()

	if err := svc.Init(ctx, testCred()); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	updated := testCred()
	updated.AppSecret = "rotated-secret"
	if err := svc.Save(ctx, updated); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	got, _, err := svc.Load(ctx)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.AppSecret != updated.AppSecret {
		t.Errorf("AppSecret = %q, want %q", got.AppSecret, updated.AppSecret)
	}
}
