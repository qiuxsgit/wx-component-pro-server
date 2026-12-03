package captcha_test

import (
	"context"
	"encoding/base64"
	"errors"
	"image/png"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/captcha"
)

func TestImageChallenge(t *testing.T) {
	ctx := context.Background()
	mc := cache.NewLocal()
	image := captcha.NewImage(mc)

	for _, tc := range []struct {
		name  string
		value func(string) string
		want  error
	}{
		{"case insensitive", strings.ToLower, nil},
		{"wrong answer", func(string) string { return "wrong" }, captcha.ErrInvalid},
		{"empty answer", func(string) string { return "" }, captcha.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			challenge, err := image.Challenge(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if challenge.Provider != "image" || challenge.CaptchaID == "" {
				t.Fatalf("invalid challenge metadata: %q %q", challenge.Provider, challenge.CaptchaID)
			}
			if _, err := png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(challenge.Image))); err != nil {
				t.Fatalf("challenge is not base64 PNG: %v", err)
			}
			answer, ok, err := mc.Get(ctx, "wxcp:captcha:"+challenge.CaptchaID)
			if err != nil || !ok || len(answer) != 4 || strings.ContainsAny(answer, "01OIl") {
				t.Fatal("invalid stored challenge answer")
			}
			if err := image.Verify(ctx, challenge.CaptchaID, tc.value(answer), ""); !errors.Is(err, tc.want) {
				t.Fatalf("Verify() = %v, want %v", err, tc.want)
			}
			if err := image.Verify(ctx, challenge.CaptchaID, answer, ""); !errors.Is(err, captcha.ErrInvalid) {
				t.Fatalf("reused challenge: Verify() = %v", err)
			}
		})
	}
}

func TestVerifyProtectsRateLimitKeys(t *testing.T) {
	ctx := context.Background()
	mc := cache.NewLocal()
	image := captcha.NewImage(mc)
	id := "ip:192.0.2.1:202612031000"
	key := "wxcp:captcha:" + id
	if err := mc.Set(ctx, key, "1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := image.Verify(ctx, id, "1", ""); !errors.Is(err, captcha.ErrInvalid) {
		t.Fatalf("Verify() = %v, want ErrInvalid", err)
	}
	if _, ok, err := mc.Get(ctx, key); err != nil || !ok {
		t.Fatalf("rate limit key was consumed: hit=%v err=%v", ok, err)
	}
}
