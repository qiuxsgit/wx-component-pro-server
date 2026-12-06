package authflow_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxcrypto"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestBoundRedirect(t *testing.T) {
	ctx := context.Background()
	mc := cache.NewLocal()
	tid, other := int64(1), int64(2)
	actor := authflow.Identity{TenantID: &tid, ActorType: oplog.ActorTenant, ActorID: 44}
	for _, invalid := range []string{"//ok.example/path", "ftp://ok.example", "https://u@ok.example", "https://other.ok.example", "https://ok.example.evil.test", "https://ok.example/?x=%zz", "https://ok.example/a\\b"} {
		if _, err := authflow.StateRedirect(ctx, mc, invalid, actor, []string{"ok.example"}); !errors.Is(err, authflow.ErrInvalidRedirect) {
			t.Fatalf("%s: %v", invalid, err)
		}
	}
	if _, err := authflow.StateRedirect(ctx, mc, "https://ok.example", actor, nil); !errors.Is(err, authflow.ErrInvalidRedirect) {
		t.Fatal(err)
	}
	for _, candidate := range []authflow.Identity{actor, {TenantID: &other, ActorType: actor.ActorType, ActorID: 44}, {TenantID: &tid, ActorType: oplog.ActorPlatform, ActorID: 44}, {TenantID: &tid, ActorType: actor.ActorType, ActorID: 45}} {
		raw, err := authflow.StateRedirect(ctx, mc, "https://OK.EXAMPLE:443/r?old=1&state=old", actor, []string{"ok.example"})
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		state := u.Query().Get("state")
		if len(state) < 43 || u.Query().Get("old") != "1" || len(u.Query()["state"]) != 1 {
			t.Fatal("invalid state redirect")
		}
		err = authflow.ConsumeState(ctx, mc, state, candidate)
		if candidate == actor && err != nil || candidate != actor && !errors.Is(err, authflow.ErrInvalidState) {
			t.Fatal(candidate, err)
		}
		if !errors.Is(authflow.ConsumeState(ctx, mc, state, actor), authflow.ErrInvalidState) {
			t.Fatal("state reused")
		}
	}
	platform := authflow.Identity{ActorType: oplog.ActorPlatform, ActorID: 44}
	raw, err := authflow.StateRedirect(ctx, mc, "https://admin.example/r", platform, nil)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	if err := authflow.ConsumeState(ctx, mc, u.Query().Get("state"), platform); err != nil {
		t.Fatal(err)
	}
}

type singleUseWx struct {
	fakeWx
	calls   atomic.Int32
	entered chan struct{}
	proceed chan struct{}
}

func (w *singleUseWx) QueryAuth(ctx context.Context, _, _, _ string) (*wxopen.AuthResult, error) {
	if w.calls.Add(1) != 1 {
		return nil, errors.New("already exchanged")
	}
	if w.entered != nil {
		close(w.entered)
		select {
		case <-w.proceed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &wxopen.AuthResult{AuthorizerAppID: "wxauth", RefreshToken: "fake"}, nil
}

type exchangeCache struct {
	cache.Cache
	contention chan struct{}
}

func (c *exchangeCache) SetNX(ctx context.Context, key, value string, ttl time.Duration) (bool, error) {
	got, err := c.Cache.SetNX(ctx, key, value, ttl)
	if !got && err == nil {
		select {
		case c.contention <- struct{}{}:
		default:
		}
	}
	return got, err
}

func TestClaimAndEventExchangeOnce(t *testing.T) {
	for _, order := range []string{"claim first", "event first", "concurrent"} {
		t.Run(order, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			wx := &singleUseWx{fakeWx: fakeWx{info: &wxopen.AuthorizerInfo{}}}
			mc := &exchangeCache{Cache: cache.NewLocal(), contention: make(chan struct{}, 1)}
			service := authflow.NewService(wx, &fakeCompToken{tok: "fake"}, &recordingStore{}, "comp", discard(), mc)
			browser := authflow.NewService(wx, &fakeCompToken{tok: "fake"}, &recordingStore{}, "comp", discard(), mc)
			event := func() error {
				return authflow.NewAuthorizedHandler(service, discard()).Handle(ctx, &callback.Message{AuthorizationCode: "sample"})
			}
			claim := func() error {
				app, err := browser.Exchange(ctx, "sample")
				if err != nil {
					return err
				}
				if app != "wxauth" {
					t.Errorf("appid=%q", app)
				}
				return authflow.ReserveClaim(ctx, mc, "sample")
			}
			var first, second error
			switch order {
			case "event first":
				first = event()
				second = claim()
			case "claim first":
				first = claim()
				second = authflow.NewUpdateAuthorizedHandler(service, discard()).Handle(ctx, &callback.Message{AuthorizationCode: "sample"})
			case "concurrent":
				wx.entered, wx.proceed = make(chan struct{}), make(chan struct{})
				done := make(chan error, 2)
				go func() { done <- event() }()
				<-wx.entered
				go func() { done <- claim() }()
				select {
				case <-mc.contention:
				case <-ctx.Done():
					close(wx.proceed)
					t.Fatal("browser never waited on event lock")
				}
				close(wx.proceed)
				first, second = <-done, <-done
			}
			if first != nil || second != nil || wx.calls.Load() != 1 {
				t.Fatalf("%v %v calls=%d", first, second, wx.calls.Load())
			}
			key := fmt.Sprintf("wxcp:authcode:%x", sha256.Sum256([]byte("sample")))
			if got, ok, err := mc.Get(ctx, key); err != nil || !ok || got != "wxauth" {
				t.Fatalf("cached=%s %v %v", got, ok, err)
			}
		})
	}
}

func TestExchangeFinishesAfterClientDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wx := &singleUseWx{fakeWx: fakeWx{info: &wxopen.AuthorizerInfo{}}, entered: make(chan struct{}), proceed: make(chan struct{})}
	svc := newService(wx, &recordingStore{})
	done := make(chan error, 1)
	go func() { _, err := svc.Exchange(ctx, "one-use"); done <- err }()
	<-wx.entered
	cancel()
	select {
	case err := <-done:
		t.Fatalf("disconnect interrupted acquired exchange: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(wx.proceed)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Exchange(context.Background(), "one-use"); err != nil || wx.calls.Load() != 1 {
		t.Fatal("mapping after disconnect", err)
	}
}

type stateRecorder struct {
	cache.Cache
	ttl  time.Duration
	key  string
	fail bool
}

func (r *stateRecorder) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	r.ttl, r.key = ttl, key
	if r.fail {
		return fmt.Errorf("cache.Redis.Set(%s): unavailable", key)
	}
	return r.Cache.Set(ctx, key, val, ttl)
}
func TestStateTTLAndErrors(t *testing.T) {
	r := &stateRecorder{Cache: cache.NewLocal()}
	actor := authflow.Identity{ActorType: oplog.ActorPlatform, ActorID: 3}
	ctx := context.Background()
	_, err := authflow.StateRedirect(ctx, r, "https://admin.example/r", actor, nil)
	if err != nil || r.ttl != 10*time.Minute {
		t.Fatal(r.ttl, err)
	}
	r.fail = true
	_, err = authflow.StateRedirect(ctx, r, "https://admin.example/r", actor, nil)
	if err == nil || strings.Contains(err.Error(), r.key) {
		t.Fatal("cache error disclosed state key")
	}
}

func TestPlatformClaimUsesStoredTarget(t *testing.T) {
	ctx := context.Background()
	mc := cache.NewLocal()
	tid := int64(193)
	for _, target := range []*int64{nil, &tid} {
		actor := authflow.Identity{TenantID: target, ActorType: oplog.ActorPlatform, ActorID: 14}
		for _, uid := range []int64{15, 14} {
			link, err := authflow.StateRedirect(ctx, mc, "https://admin.example/r", actor, nil)
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse(link)
			got, err := authflow.ConsumePlatformState(ctx, mc, u.Query().Get("state"), uid)
			if uid != actor.ActorID {
				if !errors.Is(err, authflow.ErrInvalidState) {
					t.Fatal(err)
				}
				continue
			}
			if err != nil || (got == nil) != (target == nil) || (got != nil && *got != *target) {
				t.Fatal(got, err)
			}
		}
	}
}

func TestExchangeRedactsEchoedCode(t *testing.T) {
	const code = "fake-test-authorization-code"
	svc := newService(&fakeWx{queryAuthErr: &wxopen.APIError{ErrCode: 42, ErrMsg: "invalid " + code}}, &recordingStore{})
	_, err := svc.Exchange(context.Background(), code)
	var apiErr *wxopen.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrCode != 42 || strings.Contains(err.Error(), code) {
		t.Fatal("upstream exchange error must preserve errcode and redact authorization code")
	}
}

type exchangeCacheFailure struct {
	cache.Cache
	stage string
	reads int
}

func (c *exchangeCacheFailure) Get(ctx context.Context, key string) (string, bool, error) {
	c.reads++
	if (c.stage == "initial read" && c.reads == 1) || ((c.stage == "locked read" || c.stage == "after contention") && c.reads == 2) {
		return "", false, fmt.Errorf("cache failure for %s", key)
	}
	return c.Cache.Get(ctx, key)
}
func (c *exchangeCacheFailure) SetNX(ctx context.Context, key, val string, ttl time.Duration) (bool, error) {
	if c.stage == "lock" {
		return false, fmt.Errorf("cache failure for %s", key)
	}
	return c.Cache.SetNX(ctx, key, val, ttl)
}
func (c *exchangeCacheFailure) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	if c.stage == "mapping" {
		return fmt.Errorf("cache failure for %s", key)
	}
	return c.Cache.Set(ctx, key, val, ttl)
}

type eventResult struct{ status int8 }

func (r *eventResult) InsertOrReclaim(_ context.Context, e *callback.Event) (callback.InsertMode, error) {
	e.ID = 1
	return callback.ModeFresh, nil
}
func (r *eventResult) MarkProcessed(_ context.Context, _ int64, status int8, _ string) error {
	r.status = status
	return nil
}

func deliverSignedAuthorization(t *testing.T, svc *authflow.Service, mc cache.Cache, logger *slog.Logger, code string) error {
	t.Helper()
	const app = "wxcomp"
	const token = "test-token"
	crypto, err := wxcrypto.New(token, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ", app)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := crypto.Encrypt([]byte("<xml><AppId>"+app+"</AppId><InfoType>authorized</InfoType><AuthorizationCode>"+code+"</AuthorizationCode><CreateTime>1450000000</CreateTime></xml>"), app)
	if err != nil {
		t.Fatal(err)
	}
	event := &eventResult{}
	pipe := callback.NewPipeline(callback.PipelineDeps{Crypto: crypto, Repo: event, MC: mc, Logger: logger})
	pipe.Register(callback.InfoTypeAuthorized, authflow.NewAuthorizedHandler(svc, logger))
	const ts, nonce = "1450000001", "test-nonce"
	result, err := pipe.Process(context.Background(), callback.Incoming{Source: callback.SourceComponent, Signature: wxcrypto.Sign(token, ts, nonce, encrypted), Timestamp: ts, Nonce: nonce, Body: []byte("<xml><Encrypt>" + encrypted + "</Encrypt></xml>")})
	if err != nil {
		if !result.Retriable || event.status != callback.StatusFailed {
			t.Fatalf("failed callback: %+v status=%d", result, event.status)
		}
	} else if result.Retriable || len(result.Reply) != 0 || event.status != callback.StatusSucceeded {
		t.Fatalf("successful callback: %+v status=%d", result, event.status)
	}
	return err
}

func TestEventAndClaimDuringExchangeCacheFailure(t *testing.T) {
	const code = "example-event-authorization-code"
	for _, stage := range []string{"initial read", "lock", "locked read", "after contention", "mapping"} {
		for _, signed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/event=%v", stage, signed), func(t *testing.T) {
				mc := &exchangeCacheFailure{Cache: cache.NewLocal(), stage: stage}
				if stage == "after contention" {
					key := fmt.Sprintf("wxcp:authcode:%x:lock", sha256.Sum256([]byte(code)))
					if err := mc.Cache.Set(context.Background(), key, "other worker", time.Minute); err != nil {
						t.Fatal(err)
					}
				}
				store := &recordingStore{}
				wx := &singleUseWx{fakeWx: fakeWx{info: &wxopen.AuthorizerInfo{}}}
				var logs bytes.Buffer
				logger := slog.New(slog.NewTextHandler(&logs, nil))
				svc := authflow.NewService(wx, &fakeCompToken{tok: "test"}, store, "comp", logger, mc)
				var err error
				if signed {
					err = deliverSignedAuthorization(t, svc, mc, logger, code)
				} else {
					var app string
					app, err = svc.Exchange(context.Background(), code)
					if err == nil && app != "wxauth" {
						t.Fatalf("appid=%q", app)
					}
				}
				if stage == "locked read" || stage == "after contention" || (!signed && stage != "mapping") {
					if err == nil || wx.calls.Load() != 0 || store.refreshToken != "" {
						t.Fatalf("performed ambiguous exchange: %v", err)
					}
					return
				}
				if err != nil || wx.calls.Load() != 1 || store.refreshToken != "fake" {
					t.Fatalf("exchange result %v upstream calls %d persisted credentials %t", err, wx.calls.Load(), store.refreshToken != "")
				}
				if !strings.Contains(logs.String(), "WARN") || strings.Contains(logs.String(), code) || strings.Contains(logs.String(), "wxcp:authcode:") {
					t.Fatal("expected warning without credentials/cache keys")
				}
			})
		}
	}
}

func TestSignedEventDoesNotRepeatFailedExchange(t *testing.T) {
	for _, cacheStage := range []string{"", "lock"} {
		for _, failure := range []string{"wechat", "persist"} {
			t.Run(cacheStage+"/"+failure, func(t *testing.T) {
				expected := errors.New("exchange failed")
				wx := &fakeWx{authResult: &wxopen.AuthResult{AuthorizerAppID: "app", RefreshToken: "fake"}}
				store := &recordingStore{}
				if failure == "wechat" {
					wx.queryAuthErr = expected
				} else {
					store.saveRTErr = expected
				}
				svc := authflow.NewService(wx, &fakeCompToken{tok: "test"}, store, "comp", discard(), &exchangeCacheFailure{Cache: cache.NewLocal(), stage: cacheStage})
				err := authflow.NewUpdateAuthorizedHandler(svc, discard()).Handle(context.Background(), &callback.Message{AuthorizationCode: "example"})
				if !errors.Is(err, expected) || len(wx.queryTokens) != 1 {
					t.Fatalf("err=%v calls=%d", err, len(wx.queryTokens))
				}
			})
		}
	}
}

func TestExchangeExpectedRejectsMismatchedAppID(t *testing.T) {
	ctx := context.Background()
	wechat := &fakeWx{authResult: &wxopen.AuthResult{AuthorizerAppID: "wxother", RefreshToken: "fake"}, getInfoErr: errors.New("unavailable")}
	store := &recordingStore{}
	svc := newService(wechat, store)
	if app, err := svc.ExchangeExpected(ctx, "incorrect-app", "wxregistered"); err == nil || app != "" {
		t.Fatalf("mismatched exchange: %q, %v", app, err)
	}
	if len(wechat.getInfoTokens) != 0 {
		t.Fatal("mismatched app made it past initial credential persistence")
	}
	if app, err := svc.Exchange(ctx, "cached-app"); err != nil || app != "wxother" {
		t.Fatalf("existing exchange: %q, %v", app, err)
	}
	if app, err := svc.ExchangeExpected(ctx, "cached-app", "wxregistered"); err == nil || app != "" || len(wechat.queryTokens) != 2 {
		t.Fatalf("mismatched cached exchange: %q, %v, queries=%d", app, err, len(wechat.queryTokens))
	}
}
