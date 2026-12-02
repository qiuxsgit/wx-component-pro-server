package callback_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
)

// recordingHandler 记录自己被调用了几次、拿到什么 InfoType。
type recordingHandler struct {
	calls    int
	infoType string
	err      error
}

func (h *recordingHandler) Handle(ctx context.Context, m *callback.Message) error {
	h.calls++
	h.infoType = m.InfoType
	return h.err
}

// noopStore 让管线在重放路径上不碰库 —— 重放本就不该再写流水。
type noopStore struct{}

func (noopStore) InsertOrReclaim(context.Context, *callback.Event) (callback.InsertMode, error) {
	return callback.ModeFresh, nil
}

func (noopStore) MarkProcessed(context.Context, int64, int8, string) error { return nil }

const (
	replayAppID  = "wxreplayappid00001"
	replayAESKey = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG" // 43 位
)

func newReplayPipeline(t *testing.T) (*callback.Pipeline, *wxcrypto.Crypto) {
	t.Helper()
	crypto, err := wxcrypto.New("tok3n", replayAESKey, replayAppID)
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	p := callback.NewPipeline(callback.PipelineDeps{
		Crypto: crypto,
		Repo:   noopStore{},
		MC:     cache.NewLocal(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return p, crypto
}

func encryptTicketXML(t *testing.T, crypto *wxcrypto.Crypto) string {
	t.Helper()
	plain := `<xml><AppId><![CDATA[` + replayAppID + `]]></AppId>` +
		`<InfoType><![CDATA[component_verify_ticket]]></InfoType>` +
		`<ComponentVerifyTicket><![CDATA[ticket-value]]></ComponentVerifyTicket></xml>`
	// wxcrypto.Encrypt 的实际签名是 Encrypt(plaintext []byte, appID string) (string, error)。
	enc, err := crypto.Encrypt([]byte(plain), replayAppID)
	if err != nil {
		t.Fatalf("Encrypt() error = %v", err)
	}
	return enc
}

func TestReplayRoutesToHandler(t *testing.T) {
	p, crypto := newReplayPipeline(t)
	h := &recordingHandler{}
	p.Register(callback.InfoTypeComponentVerifyTicket, h)

	if err := p.Replay(context.Background(), encryptTicketXML(t, crypto), "", callback.SourceComponent, 1); err != nil {
		t.Fatalf("Replay() error = %v", err)
	}
	if h.calls != 1 {
		t.Errorf("handler 被调用 %d 次, want 1", h.calls)
	}
	if h.infoType != callback.InfoTypeComponentVerifyTicket {
		t.Errorf("infoType = %q, want %q", h.infoType, callback.InfoTypeComponentVerifyTicket)
	}
}

// 重放必须绕过幂等：同一条连放两次都要真的执行，否则重放毫无意义。
func TestReplayIgnoresIdempotency(t *testing.T) {
	p, crypto := newReplayPipeline(t)
	h := &recordingHandler{}
	p.Register(callback.InfoTypeComponentVerifyTicket, h)
	raw := encryptTicketXML(t, crypto)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if err := p.Replay(ctx, raw, "", callback.SourceComponent, 1); err != nil {
			t.Fatalf("第 %d 次 Replay() error = %v", i, err)
		}
	}
	if h.calls != 2 {
		t.Errorf("handler 被调用 %d 次, want 2", h.calls)
	}
}

func TestReplayRejectsUnregisteredInfoType(t *testing.T) {
	p, crypto := newReplayPipeline(t)

	err := p.Replay(context.Background(), encryptTicketXML(t, crypto), "", callback.SourceComponent, 1)
	if !errors.Is(err, callback.ErrNoHandler) {
		t.Fatalf("err = %v, want ErrNoHandler", err)
	}
}

func TestReplayRejectsUndecryptablePayload(t *testing.T) {
	p, _ := newReplayPipeline(t)

	if err := p.Replay(context.Background(), strings.Repeat("A", 64), "", callback.SourceComponent, 1); err == nil {
		t.Fatal("Replay() error = nil, want non-nil")
	}
}

// 重放同样要校验 AppId：库里可能存着历史上换 appid 之前的流水。
func TestReplayRejectsForeignAppID(t *testing.T) {
	p, _ := newReplayPipeline(t)
	other, err := wxcrypto.New("tok3n", replayAESKey, "wxsomeotherappid01")
	if err != nil {
		t.Fatalf("wxcrypto.New() error = %v", err)
	}
	foreign := encryptTicketXML(t, other)

	if err := p.Replay(context.Background(), foreign, "", callback.SourceComponent, 1); err == nil {
		t.Fatal("Replay() error = nil, want non-nil")
	}
}
