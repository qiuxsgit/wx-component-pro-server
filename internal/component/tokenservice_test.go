package component

import (
	"context"
	"errors"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/token"
)

// fakeTicketReader 替代真实仓储。
type fakeTicketReader struct {
	secret *Secret
	err    error
}

func (f *fakeTicketReader) Get(context.Context, string, string) (*Secret, error) {
	return f.secret, f.err
}

// fakeComponentTokenClient 替代真实微信客户端。
type fakeComponentTokenClient struct {
	token     string
	expiresIn int
	err       error
	gotTicket string
}

func (f *fakeComponentTokenClient) ComponentAccessToken(_ context.Context, _, _, verifyTicket string) (string, int, error) {
	f.gotTicket = verifyTicket
	return f.token, f.expiresIn, f.err
}

func testCfg() config.ComponentConfig {
	return config.ComponentConfig{AppID: "wxcomp", AppSecret: "secret"}
}

// ticket 尚未落库时必须报 ErrTicketNotReady，而不是拿空串去换 token。
// 这条决定了 /inner/component-access-token 能否返回 1001 而不是假装成功。
func TestFetcherReportsTicketNotReady(t *testing.T) {
	cases := []struct {
		name string
		repo *fakeTicketReader
	}{
		{name: "从未收到过 ticket", repo: &fakeTicketReader{err: ErrNotFound}},
		{name: "有记录但值为空", repo: &fakeTicketReader{secret: &Secret{Value: ""}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wx := &fakeComponentTokenClient{token: "should-not-be-used"}
			fetch := newComponentTokenFetcher(tc.repo, wx, testCfg())

			_, _, err := fetch(context.Background())
			if !errors.Is(err, ErrTicketNotReady) {
				t.Fatalf("error = %v, want ErrTicketNotReady", err)
			}
			if wx.gotTicket != "" {
				t.Fatal("ticket 缺失时不应调用微信接口")
			}
		})
	}
}

// 正常路径：把最新 ticket 交给微信换 token，并对过期时刻留出安全余量。
func TestFetcherUsesLatestTicketAndPadsExpiry(t *testing.T) {
	repo := &fakeTicketReader{secret: &Secret{Value: "ticket-abc"}}
	wx := &fakeComponentTokenClient{token: "ctok", expiresIn: 7200}
	fetch := newComponentTokenFetcher(repo, wx, testCfg())

	before := time.Now()
	got, expiresAt, err := fetch(context.Background())
	if err != nil {
		t.Fatalf("fetch() error = %v", err)
	}
	if got != "ctok" {
		t.Fatalf("token = %q, want ctok", got)
	}
	if wx.gotTicket != "ticket-abc" {
		t.Fatalf("送给微信的 ticket = %q, want ticket-abc", wx.gotTicket)
	}

	// 过期时刻应比微信给的 7200s 提前一个安全垫，避免时钟漂移导致用到已失效的 token。
	wantMax := before.Add(7200*time.Second - token.DefaultExpirySafetyPad + time.Minute)
	wantMin := before.Add(7200*time.Second - token.DefaultExpirySafetyPad - time.Minute)
	if expiresAt.After(wantMax) || expiresAt.Before(wantMin) {
		t.Fatalf("expiresAt = %v, want 约 %v（7200s 减去安全垫）", expiresAt, wantMin)
	}
}

// 微信接口失败必须原样冒泡，不能吞掉。
func TestFetcherPropagatesWechatError(t *testing.T) {
	wantErr := errors.New("wechat down")
	repo := &fakeTicketReader{secret: &Secret{Value: "ticket-abc"}}
	wx := &fakeComponentTokenClient{err: wantErr}
	fetch := newComponentTokenFetcher(repo, wx, testCfg())

	if _, _, err := fetch(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want wrap %v", err, wantErr)
	}
}

// expiresIn<=0 必须报错，而不是把 expiresAt 静默设成"现在"——那会让 token.Refresher
// 的缓存 TTL 变成非正数、写缓存被跳过、每次都同步取号，一次微信畸形响应就能造成
// 持续的取号风暴（把有配额的 api_component_token 打进限流）。
func TestFetcherRejectsNonPositiveExpiresIn(t *testing.T) {
	repo := &fakeTicketReader{secret: &Secret{Value: "ticket-abc"}}
	wx := &fakeComponentTokenClient{token: "ctok", expiresIn: 0}
	fetch := newComponentTokenFetcher(repo, wx, testCfg())

	if _, _, err := fetch(context.Background()); err == nil {
		t.Fatal("fetch() error = nil, want 非 nil（expires_in<=0 必须报错，不能静默接受）")
	}
}
