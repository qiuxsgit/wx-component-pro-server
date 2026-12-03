package dispatch_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

const testMasterKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

// memStore 是 dispatch.Store 的内存实现，语义与 Repository 逐条对齐：
// Save 的 UPDATE 分支**不碰 secret_enc**（那是「首次创建才出明文密钥」的落点），
// SaveSecret / Delete 在无行时返回 ErrNoEndpoint。
type memStore struct {
	row *dispatch.Row
}

func (m *memStore) Get(_ context.Context, appID string) (*dispatch.Row, error) {
	if m.row == nil || m.row.AuthorizerAppID != appID {
		return nil, dispatch.ErrNoEndpoint
	}
	cp := *m.row
	return &cp, nil
}

func (m *memStore) Save(_ context.Context, row *dispatch.Row, allowPrivate bool) (bool, error) {
	if m.row != nil && m.row.AuthorizerAppID == row.AuthorizerAppID {
		m.row.URL = row.URL
		m.row.Enabled = row.Enabled
		m.row.PublicOnly = !allowPrivate && (m.row.PublicOnly || row.PublicOnly)
		return false, nil
	}
	cp := *row
	m.row = &cp
	return true, nil
}

func (m *memStore) SaveSecret(_ context.Context, appID, secretEnc string) error {
	if m.row == nil || m.row.AuthorizerAppID != appID {
		return dispatch.ErrNoEndpoint
	}
	m.row.SecretEnc = secretEnc
	return nil
}

func (m *memStore) Delete(_ context.Context, appID string) error {
	if m.row == nil || m.row.AuthorizerAppID != appID {
		return dispatch.ErrNoEndpoint
	}
	m.row = nil
	return nil
}

func newService(t *testing.T) (*dispatch.Service, *memStore) {
	t.Helper()
	box, err := secretbox.New(testMasterKey)
	if err != nil {
		t.Fatalf("secretbox.New() error = %v", err)
	}
	store := &memStore{}
	return dispatch.NewService(store, box), store
}

const svcAppID = "wxsvcappid000001"

// 密钥往返：Save 生成的明文必须能被 Resolve 原样解出来。
// 这条同时钉住「库里存的是密文」——store 里的值不等于明文。
func TestSaveThenResolveRoundTripsSecret(t *testing.T) {
	svc, store := newService(t)
	ctx := context.Background()

	res, err := svc.Save(ctx, svcAppID, "https://downstream.example/wx", true)
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if !res.Created {
		t.Fatal("Created = false, want true（首次保存）")
	}
	if res.Secret == "" {
		t.Fatal("Secret 为空, want 首次创建时返回明文")
	}
	if store.row.SecretEnc == res.Secret {
		t.Fatal("库里存的是明文密钥，want 密文")
	}

	ep, err := svc.Resolve(ctx, svcAppID)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if ep.Secret != res.Secret {
		t.Fatalf("Resolve 出的密钥 = %q, want %q", ep.Secret, res.Secret)
	}
}

// 第二次 Save 是更新：**不返回明文**，也不改库里的密钥。
// 这一条是「明文只在生成的那一次出」那条边界的正面用例。
func TestSaveSecondTimeNeitherReturnsNorRotatesSecret(t *testing.T) {
	svc, store := newService(t)
	ctx := context.Background()

	if _, err := svc.Save(ctx, svcAppID, "https://a.example/wx", true); err != nil {
		t.Fatalf("首次 Save() error = %v", err)
	}
	encBefore := store.row.SecretEnc

	second, err := svc.Save(ctx, svcAppID, "https://b.example/wx", false)
	if err != nil {
		t.Fatalf("再次 Save() error = %v", err)
	}
	if second.Created {
		t.Fatal("Created = true, want false（第二次是更新）")
	}
	if second.Secret != "" {
		t.Fatalf("Secret = %q, want 空串（更新不返回明文）", second.Secret)
	}
	if store.row.SecretEnc != encBefore {
		t.Fatal("更新改动了 secret_enc，want 保持不变")
	}
	if store.row.URL != "https://b.example/wx" || store.row.Enabled {
		t.Fatalf("库里 url/enabled = %q/%v, want b.example/false", store.row.URL, store.row.Enabled)
	}
}

// Get 恒出掩码，绝不出明文。
func TestGetReturnsMaskedSecretOnly(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()

	res, err := svc.Save(ctx, svcAppID, "https://downstream.example/wx", true)
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	ep, err := svc.Get(ctx, svcAppID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if ep.Secret == res.Secret {
		t.Fatal("Get 出了明文密钥, want 掩码")
	}
	if !strings.Contains(ep.Secret, "••••••••") {
		t.Fatalf("Get 出的 Secret = %q, want 含掩码圆点", ep.Secret)
	}
	if ep.Secret != dispatch.MaskSecret(res.Secret) {
		t.Fatalf("掩码 = %q, want %q", ep.Secret, dispatch.MaskSecret(res.Secret))
	}
}

// RotateSecret 换出一把新钥匙，且 Resolve 立刻看到新值。
func TestRotateSecretReplacesStoredSecret(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()

	first, err := svc.Save(ctx, svcAppID, "https://downstream.example/wx", true)
	if err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	rotated, err := svc.RotateSecret(ctx, svcAppID)
	if err != nil {
		t.Fatalf("RotateSecret() error = %v", err)
	}
	if rotated == first.Secret {
		t.Fatal("重置后密钥没变")
	}

	ep, err := svc.Resolve(ctx, svcAppID)
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if ep.Secret != rotated {
		t.Fatalf("Resolve 出的密钥 = %q, want 重置后的值", ep.Secret)
	}
}

// 没配过就重置 / 删除 → ErrNoEndpoint，不是「静默成功」。
func TestRotateAndDeleteOnMissingConfigReturnErrNoEndpoint(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()

	if _, err := svc.RotateSecret(ctx, svcAppID); !errors.Is(err, dispatch.ErrNoEndpoint) {
		t.Fatalf("RotateSecret err = %v, want ErrNoEndpoint", err)
	}
	if err := svc.Delete(ctx, svcAppID); !errors.Is(err, dispatch.ErrNoEndpoint) {
		t.Fatalf("Delete err = %v, want ErrNoEndpoint", err)
	}
	if _, err := svc.Get(ctx, svcAppID); !errors.Is(err, dispatch.ErrNoEndpoint) {
		t.Fatalf("Get err = %v, want ErrNoEndpoint", err)
	}
}

// 停用的配置：Resolve 要返回 ErrDisabled 而不是 ErrNoEndpoint ——
// 管线用这两者的差别决定 process_error 写「未配置」还是「已停用」，
// 排障时靠它区分「漏配了」与「有人临时关了」。
func TestResolveOnDisabledReturnsErrDisabled(t *testing.T) {
	svc, _ := newService(t)
	ctx := context.Background()

	if _, err := svc.Save(ctx, svcAppID, "https://downstream.example/wx", false); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if _, err := svc.Resolve(ctx, svcAppID); !errors.Is(err, dispatch.ErrDisabled) {
		t.Fatalf("Resolve err = %v, want ErrDisabled", err)
	}
	// 停用不影响管理端读配置 —— 界面要能显示「配着但关了」。
	if _, err := svc.Get(ctx, svcAppID); err != nil {
		t.Fatalf("Get() error = %v, want nil（停用仍读得出来）", err)
	}
}

// 主密钥换掉后 Get 仍要能回话（只是掩码退化），而 Resolve 必须报错 ——
// 转发要用真值，拿不到就该让流水标失败、让微信重推。
func TestWrongMasterKeyDegradesGetButFailsResolve(t *testing.T) {
	svc, store := newService(t)
	ctx := context.Background()
	if _, err := svc.Save(ctx, svcAppID, "https://downstream.example/wx", true); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	otherBox, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatalf("secretbox.New() error = %v", err)
	}
	svcWithOtherKey := dispatch.NewService(store, otherBox)

	ep, err := svcWithOtherKey.Get(ctx, svcAppID)
	if err != nil {
		t.Fatalf("Get() error = %v, want nil（地址还在，界面要能显示）", err)
	}
	if ep.URL != "https://downstream.example/wx" {
		t.Fatalf("URL = %q, want 原值", ep.URL)
	}
	if _, err := svcWithOtherKey.Resolve(ctx, svcAppID); err == nil {
		t.Fatal("Resolve() error = nil, want 解密失败")
	}
}

func TestGenerateSecretShape(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 8; i++ {
		s, err := dispatch.GenerateSecret()
		if err != nil {
			t.Fatalf("GenerateSecret() error = %v", err)
		}
		if !strings.HasPrefix(s, "wxc_ep_") {
			t.Fatalf("密钥 = %q, want wxc_ep_ 前缀", s)
		}
		if len(s) != len("wxc_ep_")+64 {
			t.Fatalf("密钥长度 = %d, want %d", len(s), len("wxc_ep_")+64)
		}
		if seen[s] {
			t.Fatal("两次生成出了同一个密钥")
		}
		seen[s] = true
	}
}

func TestMaskSecret(t *testing.T) {
	tests := map[string]struct{ in, want string }{
		"正常":     {"wxc_ep_9f2b0000000000003c7a", "wxc_ep_9f2b••••••••3c7a"},
		"无前缀":    {"9f2b0000000000003c7a", "wxc_ep_9f2b••••••••3c7a"},
		"过短整体打掉": {"wxc_ep_abc", "wxc_ep_••••••••"},
		"空串":     {"", "wxc_ep_••••••••"},
	}
	for name, tc := range tests {
		if got := dispatch.MaskSecret(tc.in); got != tc.want {
			t.Errorf("%s: MaskSecret(%q) = %q, want %q", name, tc.in, got, tc.want)
		}
	}
}

func TestValidateURL(t *testing.T) {
	ok := []string{
		"https://downstream.example/wx/callback",
		"http://10.0.0.5:8080/wx",
		// **内网地址是合法的**：下游本来就大概率在内网，这是功能不是漏洞。
		"http://127.0.0.1:9000/hook",
		"https://example.com/a?b=c",
	}
	for _, u := range ok {
		if err := dispatch.ValidateURL(u); err != nil {
			t.Errorf("ValidateURL(%q) error = %v, want nil", u, err)
		}
	}

	bad := map[string]string{
		"空串":       "",
		"缺协议":      "downstream.example/wx",
		"协议不对":     "ftp://downstream.example/wx",
		"缺主机":      "https:///wx",
		"带 user":   "https://u:p@downstream.example/wx",
		"带 # 片段":   "https://downstream.example/wx#frag",
		"超 512 字符": "https://downstream.example/" + strings.Repeat("a", 512),
	}
	for name, u := range bad {
		err := dispatch.ValidateURL(u)
		if err == nil {
			t.Errorf("%s: ValidateURL(%q) error = nil, want non-nil", name, u)
			continue
		}
		var invalid *dispatch.InvalidURLError
		if !errors.As(err, &invalid) {
			t.Errorf("%s: err 类型 = %T, want *InvalidURLError（adminapi 靠它转 400）", name, err)
			continue
		}
		if invalid.Reason == "" {
			t.Errorf("%s: Reason 为空 —— 它就是给人看的那句话", name)
		}
	}
}

// Save 会先校验地址，非法地址一个字节都不该落库。
func TestSaveRejectsInvalidURLBeforeWriting(t *testing.T) {
	svc, store := newService(t)

	if _, err := svc.Save(context.Background(), svcAppID, "ftp://nope/x", true); err == nil {
		t.Fatal("Save() error = nil, want 地址校验失败")
	}
	if store.row != nil {
		t.Fatal("非法地址仍落库了")
	}
}

func TestTenantSavePersistsPublicNetworkPolicy(t *testing.T) {
	s, _ := newService(t)
	ctx := context.Background()
	for _, host := range []string{"127.0.0.1", "10.0.0.1", "169.254.1.1", "100.64.0.1", "0.1.2.3", "192.0.2.1", "240.0.0.1", "[::ffff:127.0.0.1]", "[2001:db8::1]", "[2002::1]", "[fc00::1]", "[64:ff9b::1]"} {
		_, err := s.SavePublic(ctx, svcAppID, "https://"+host, true)
		var invalid *dispatch.InvalidURLError
		if !errors.As(err, &invalid) {
			t.Fatalf("host %s returned %v", host, err)
		}
	}
	for i, write := range []struct {
		url    string
		public bool
	}{
		{"https://notify.example", true}, {"http://127.0.0.1", false}, {"https://8.8.8.8", true},
	} {
		save := s.SaveAllowPrivate
		if write.public {
			save = s.SavePublic
		}
		res, err := save(ctx, svcAppID, write.url, true)
		if err != nil || res.Created != (i == 0) || (res.Secret != "") != (i == 0) {
			t.Fatalf("save %+v %v", res, err)
		}
		ep, err := s.Resolve(ctx, svcAppID)
		if err != nil || ep.PublicOnly != write.public || ep.URL != write.url {
			t.Fatalf("resolve %+v %v", ep, err)
		}
	}
}

func (m *memStore) GetForTenant(ctx context.Context, appID string, _ int64) (*dispatch.Row, error) {
	return m.Get(ctx, appID)
}

func (m *memStore) WithTenant(_ context.Context, _ int64, _ string, op func(dispatch.Store) error) error {
	return op(m)
}
