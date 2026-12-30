package mpregistration

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

func TestRegistrationBridge(t *testing.T) {
	ctx := t.Context()
	mc := cache.NewLocal()
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://console.example"
	b := NewBridge(mc, box, func(context.Context) (platformsetting.ConsoleOrigins, error) {
		return platformsetting.ConsoleOrigins{Console: origin}, nil
	})
	actor := Actor{TenantID: 1, AccountID: 5, SessionVersion: 3, Platform: true}
	const id = 8
	start := StartResult{Attempt: &Attempt{ID: id, ExpiresAt: time.Now().Add(time.Minute)}, URL: "https://mp.weixin.qq.com/cgi-bin/fastregisterauth?appid=wx&redirect_uri=" + url.QueryEscape(origin+"/tenants/1/mini-program-registration/8?state=original")}
	link, err := b.Prepare(ctx, actor, origin, start)
	if err != nil || !strings.HasPrefix(link, origin+LaunchPath) || strings.Contains(link, "original") {
		t.Fatal(err, link)
	}
	u, _ := url.Parse(link)
	launch := u.Query().Get("state")
	target, err := b.Launch(ctx, launch)
	if err != nil || strings.Contains(target, "original") {
		t.Fatal(err, target)
	}
	if _, err = b.Launch(ctx, launch); !errors.Is(err, ErrState) {
		t.Fatal(err)
	}
	wx, _ := url.Parse(target)
	redirect, _ := url.Parse(wx.Query().Get("redirect_uri"))
	state := redirect.Query().Get("state")
	if redirect.Host != "console.example" || redirect.Path != ReturnPath || state == "" || state == launch {
		t.Fatal(redirect)
	}
	if err = b.Receive(ctx, state, "ticket"); err != nil {
		t.Fatal(err)
	}
	if err = b.Receive(ctx, state, "other"); !errors.Is(err, ErrState) {
		t.Fatal(err)
	}
	for _, other := range []Actor{
		{TenantID: 1, AccountID: 5, SessionVersion: 3},
		{TenantID: 2, AccountID: 5, SessionVersion: 3, Platform: true},
		{TenantID: 1, AccountID: 6, SessionVersion: 3, Platform: true},
		{TenantID: 1, AccountID: 5, SessionVersion: 4, Platform: true},
	} {
		if ok, err := b.Ready(ctx, other, id); ok || err != nil {
			t.Fatal(other, ok, err)
		}
		if _, _, err := b.Take(ctx, other, id); !errors.Is(err, ErrState) {
			t.Fatal(other, err)
		}
	}
	if ok, err := b.Ready(ctx, actor, id); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if v, ok, err := mc.Get(ctx, resumeKey(actor, id)); !ok || err != nil || strings.Contains(v, "ticket") {
		t.Fatal("unencrypted or missing receipt")
	}
	if state, ticket, err := b.Take(ctx, actor, id); err != nil || state != "original" || ticket != "ticket" {
		t.Fatal(err)
	}
	if _, _, err = b.Take(ctx, actor, id); !errors.Is(err, ErrState) {
		t.Fatal(err)
	}
}
