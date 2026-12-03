package sms

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

const testPhone = "13800000000"
const testIP = "192.0.2.1"

type senderFunc func(context.Context, string, string) error

func (f senderFunc) Send(ctx context.Context, phone, code string) error {
	return f(ctx, phone, code)
}

type dailyLimit int

func (l dailyLimit) Get(context.Context) (*platformsetting.Settings, error) {
	return &platformsetting.Settings{SMSDailyLimit: int(l)}, nil
}

func newTestService(limit int) (*Service, *string) {
	var code string
	sender := senderFunc(func(_ context.Context, _ string, value string) error {
		code = value
		return nil
	})
	return NewService(cache.NewLocal(), sender, dailyLimit(limit), slog.New(slog.NewTextHandler(io.Discard, nil))), &code
}

func TestSendCooldownAcrossScenes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, _ := newTestService(100)
		ctx := t.Context()
		if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err != nil {
			t.Fatal(err)
		}
		time.Sleep(59 * time.Second)
		if err := svc.Send(ctx, testPhone, SceneResetPassword, testIP); !errors.Is(err, ErrTooFrequent) {
			t.Fatalf("during cooldown: %v", err)
		}
		time.Sleep(2 * time.Second)
		if err := svc.Send(ctx, testPhone, SceneResetPassword, testIP); err != nil {
			t.Fatalf("after cooldown: %v", err)
		}
	})
}

func TestSendPhoneDailyLimitResetsAtChinaMidnight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, _ := newTestService(100)
		ctx := t.Context()
		for range 10 {
			if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute + time.Second)
		}
		if err := svc.Send(ctx, testPhone, SceneLogin, testIP); !errors.Is(err, ErrTooFrequent) {
			t.Fatalf("phone daily limit: %v", err)
		}
		midnight := time.Date(2000, 1, 1, 16, 0, 0, 0, time.UTC)
		time.Sleep(time.Until(midnight))
		if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err != nil {
			t.Fatalf("after China midnight: %v", err)
		}
	})
}

func TestSendIPHourlyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, _ := newTestService(100)
		ctx := t.Context()
		for i := range 20 {
			phone := fmt.Sprintf("138000000%02d", i)
			if err := svc.Send(ctx, phone, SceneLogin, testIP); err != nil {
				t.Fatal(err)
			}
		}
		const phone = "13900000000"
		if err := svc.Send(ctx, phone, SceneLogin, testIP); !errors.Is(err, ErrTooFrequent) {
			t.Fatalf("IP limit: %v", err)
		}
		time.Sleep(time.Hour)
		if err := svc.Send(ctx, phone, SceneLogin, testIP); err != nil {
			t.Fatalf("after hour rollover: %v", err)
		}
	})
}

func TestSendPlatformDailyLimit(t *testing.T) {
	ctx := t.Context()
	var log bytes.Buffer
	var sends int
	sender := senderFunc(func(context.Context, string, string) error {
		sends++
		return nil
	})
	svc := NewService(cache.NewLocal(), sender, dailyLimit(1), slog.New(slog.NewTextHandler(&log, nil)))
	if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err != nil {
		t.Fatal(err)
	}
	const otherPhone = "13900000000"
	if err := svc.Send(ctx, otherPhone, SceneLogin, testIP); !errors.Is(err, ErrDailyQuota) {
		t.Fatalf("platform daily limit: %v", err)
	}
	if sends != 1 {
		t.Fatalf("provider got %d calls", sends)
	}
	if !bytes.Contains(log.Bytes(), []byte("level=ERROR")) || bytes.Contains(log.Bytes(), []byte(otherPhone)) || bytes.Contains(log.Bytes(), []byte(testIP)) {
		t.Fatalf("expected an error log without phone or IP")
	}
	disabled, _ := newTestService(0)
	if err := disabled.Send(ctx, testPhone, SceneLogin, testIP); !errors.Is(err, ErrDailyQuota) {
		t.Fatalf("disabled by platform limit: %v", err)
	}
}

type cancelCheckingCache struct{ cache.Cache }

func (c cancelCheckingCache) ReleaseLock(ctx context.Context, key, token string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Cache.ReleaseLock(ctx, key, token)
}

func (c cancelCheckingCache) ReturnQuota(ctx context.Context, keys []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.Cache.ReturnQuota(ctx, keys)
}

func TestSendProviderFailureReleasesCooldownAndQuota(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var sends int
	var firstCode string
	sender := senderFunc(func(_ context.Context, phone, code string) error {
		sends++
		if sends == 1 {
			firstCode = code
			cancel()
			return errors.New(phone + code)
		}
		return nil
	})
	svc := NewService(cancelCheckingCache{cache.NewLocal()}, sender, dailyLimit(1), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err == nil || bytes.Contains([]byte(err.Error()), []byte(testPhone+firstCode)) {
		t.Fatal("expected a sanitized provider error")
	}
	if err := svc.Verify(t.Context(), testPhone, SceneLogin, firstCode); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("failed send left a valid code: %v", err)
	}
	if err := svc.Send(t.Context(), testPhone, SceneLogin, testIP); err != nil {
		t.Fatalf("retry after provider failure: %v", err)
	}
}

type failedSetCache struct{ cache.Cache }

func (failedSetCache) Set(context.Context, string, string, time.Duration) error {
	return errors.New("cache write failed")
}

func TestSendProviderSuccessKeepsQuotaWhenCodeWriteFails(t *testing.T) {
	ctx := t.Context()
	var sends int
	sender := senderFunc(func(context.Context, string, string) error {
		sends++
		return nil
	})
	svc := NewService(failedSetCache{cache.NewLocal()}, sender, dailyLimit(1), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err == nil {
		t.Fatal("expected the cache write error")
	}
	if err := svc.Send(ctx, testPhone, SceneLogin, testIP); !errors.Is(err, ErrTooFrequent) {
		t.Fatalf("cooldown after provider success: %v", err)
	}
	if err := svc.Send(ctx, "13900000000", SceneLogin, testIP); !errors.Is(err, ErrDailyQuota) {
		t.Fatalf("quota after provider success: %v", err)
	}
	if sends != 1 {
		t.Fatalf("provider got %d calls", sends)
	}
}

func TestSendUnknownDeliveryKeepsCooldownAndQuota(t *testing.T) {
	ctx := t.Context()
	var generated string
	sender := senderFunc(func(_ context.Context, _, code string) error {
		generated = code
		return errDeliveryUnknown
	})
	svc := NewService(cache.NewLocal(), sender, dailyLimit(1), slog.New(slog.DiscardHandler))
	if err := svc.Send(ctx, testPhone, SceneLogin, testIP); !errors.Is(err, errDeliveryUnknown) {
		t.Fatalf("delivery error = %v", err)
	}
	if err := svc.Verify(ctx, testPhone, SceneLogin, generated); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("uncertain delivery left a valid code: %v", err)
	}
	if err := svc.Send(ctx, testPhone, SceneLogin, testIP); !errors.Is(err, ErrTooFrequent) {
		t.Fatalf("cooldown after uncertain delivery: %v", err)
	}
	if err := svc.Send(ctx, "13900000000", SceneLogin, testIP); !errors.Is(err, ErrDailyQuota) {
		t.Fatalf("quota after uncertain delivery: %v", err)
	}
}

func TestVerifyRejectsAfterFiveAttempts(t *testing.T) {
	svc, code := newTestService(100)
	ctx := t.Context()
	if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if err := svc.Verify(ctx, testPhone, SceneLogin, "wrong!"); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("incorrect code: %v", err)
		}
	}
	if err := svc.Verify(ctx, testPhone, SceneLogin, *code); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("correct code after five wrong attempts: %v", err)
	}
}

func TestVerifySceneIsolationAndSingleUse(t *testing.T) {
	svc, code := newTestService(100)
	ctx := t.Context()
	if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9]{6}$`).MatchString(*code) {
		t.Fatal("expected a six-digit code")
	}
	if err := svc.Verify(ctx, testPhone, SceneResetPassword, *code); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("code from different scene: %v", err)
	}
	var successes atomic.Int32
	var group sync.WaitGroup
	for range 20 {
		group.Go(func() {
			err := svc.Verify(ctx, testPhone, SceneLogin, *code)
			if err == nil {
				successes.Add(1)
			} else if !errors.Is(err, ErrInvalidCode) {
				t.Errorf("verify: %v", err)
			}
		})
	}
	group.Wait()
	if successes.Load() != 1 {
		t.Fatalf("successful verifications: %d", successes.Load())
	}
}

func TestVerifyFailedAttemptKeepsOriginalExpiration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc, code := newTestService(100)
		ctx := t.Context()
		if err := svc.Send(ctx, testPhone, SceneLogin, testIP); err != nil {
			t.Fatal(err)
		}
		time.Sleep(4 * time.Minute)
		if err := svc.Verify(ctx, testPhone, SceneLogin, "wrong!"); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("incorrect code: %v", err)
		}
		time.Sleep(time.Minute + time.Second)
		if err := svc.Verify(ctx, testPhone, SceneLogin, *code); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("expired code: %v", err)
		}
	})
}

func TestSendUnavailableWithoutSender(t *testing.T) {
	svc := NewService(cache.NewLocal(), nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := svc.Send(t.Context(), testPhone, SceneLogin, testIP); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing sender: %v", err)
	}
}

func TestSendDefaultsToProcessLogger(t *testing.T) {
	sender := senderFunc(func(context.Context, string, string) error { return nil })
	svc := NewService(cache.NewLocal(), sender, dailyLimit(0), nil)
	if err := svc.Send(t.Context(), testPhone, SceneLogin, testIP); !errors.Is(err, ErrDailyQuota) {
		t.Fatalf("disabled by platform limit: %v", err)
	}
}

func TestValidScene(t *testing.T) {
	for _, scene := range []string{SceneLogin, SceneResetPassword} {
		if !ValidScene(scene) {
			t.Errorf("invalid scene %q", scene)
		}
	}
	if ValidScene("") || ValidScene("unknown") {
		t.Fatal("accepted an unknown scene")
	}
}
