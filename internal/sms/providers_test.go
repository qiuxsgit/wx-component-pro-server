package sms

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func TestRotationPerPhone(t *testing.T) {
	testRotationPerPhone(t, cache.NewLocal(), "1", "2")
}

func TestRedisRotationPerPhone(t *testing.T) {
	addr := os.Getenv("WXC_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("需要 WXC_TEST_REDIS_ADDR")
	}
	mc := cache.NewRedis(addr, "", 0)
	const first = "test-sms-rotation-1"
	const second = "test-sms-rotation-2"
	for _, phone := range []string{first, second} {
		key := "wxcp:sms:cursor:" + phone
		if err := mc.Del(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := mc.Del(context.Background(), key); err != nil {
				t.Error(err)
			}
		})
	}
	testRotationPerPhone(t, mc, first, second)
}

func testRotationPerPhone(t *testing.T, mc cache.Cache, first, second string) {
	t.Helper()
	var calls []string
	providers := []ProviderConfig{{Provider: "a", Enabled: true}, {Provider: "off"}, {Provider: "b", Enabled: true}, {Provider: "c", Enabled: true}}
	factories := map[string]senderFactory{}
	for i, p := range providers {
		providers[i].AccessKeyID = "id"
		providers[i].AccessKeySecret = "secret"
		providers[i].SignName = "sign"
		providers[i].TemplateCode = "template"
		factories[p.Provider] = func(ProviderConfig) (Sender, error) {
			return senderFunc(func(_ context.Context, phone, _ string) error {
				calls = append(calls, p.Provider)
				if p.Provider == "b" {
					return errDeliveryUnknown
				}
				return nil
			}), nil
		}
	}
	sender := rotation{read: func(context.Context) ([]ProviderConfig, error) { return providers, nil }, factories: factories, cache: mc}
	for _, phone := range []string{first, first, second, first, second, first} {
		if err := sender.Send(t.Context(), phone, "123456"); err != nil && !errors.Is(err, errDeliveryUnknown) {
			t.Fatal(err)
		}
	}
	if got := strings.Join(calls, ","); got != "a,b,a,c,b,a" {
		t.Fatal(got)
	}
}

func TestProviderEditsPreserveSecrets(t *testing.T) {
	prev := []ProviderConfig{{Provider: "aliyun", AccessKeyID: "test-ak-id", AccessKeySecret: "test-ak-secret"}}
	edit := []ProviderConfig{{Provider: "aliyun", Enabled: true, SignName: "sign", TemplateCode: "template"}}
	merged, err := mergeProviders(prev, edit)
	if err != nil || merged[0].AccessKeySecret != prev[0].AccessKeySecret || merged[0].AccessKeyID != prev[0].AccessKeyID {
		t.Fatal("lost credential", err)
	}
	view, _ := json.Marshal(providerViews(merged))
	if strings.Contains(string(view), "test-ak") || !strings.Contains(string(view), `"access_key_secret_configured":true`) {
		t.Fatal("unsafe or incomplete view")
	}
	if _, err := mergeProviders(nil, edit); !errors.Is(err, ErrProviderConfig) {
		t.Fatal("incomplete configuration accepted")
	}
}

func TestUnavailableProviderReturnsReservedQuota(t *testing.T) {
	mc := cache.NewLocal()
	disabled := true
	sender := senderFunc(func(context.Context, string, string) error {
		if disabled {
			return ErrUnavailable
		}
		return nil
	})
	svc := NewService(mc, sender, dailyLimit(1), nil)
	if err := svc.Send(t.Context(), testPhone, SceneLogin, testIP); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("disabled provider: %v", err)
	}
	disabled = false
	if err := svc.Send(t.Context(), testPhone, SceneLogin, testIP); err != nil {
		t.Fatalf("reserved quota or cooldown not released: %v", err)
	}
}
