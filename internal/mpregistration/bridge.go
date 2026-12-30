package mpregistration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

const (
	LaunchPath   = "/api/v1/auth/mini-program-registration/launch"
	ReturnPath   = "/api/v1/auth/mini-program-registration/return"
	bridgePrefix = "wxcp:registration:"
)

// Bridge keeps WeChat credentials off both clients. Each hop has a different,
// single-use handle. Only the starter's authenticated session can resume.
type Bridge struct {
	cache   cache.Cache
	box     *secretbox.Box
	origins func(context.Context) (platformsetting.ConsoleOrigins, error)
}

func NewBridge(mc cache.Cache, box *secretbox.Box, origins func(context.Context) (platformsetting.ConsoleOrigins, error)) *Bridge {
	return &Bridge{mc, box, origins}
}

func (b *Bridge) Console(ctx context.Context) (string, error) {
	origins, err := b.origins(ctx)
	if err != nil {
		return "", err
	}
	return origins.Console, nil
}

type hop struct {
	Actor                           Actor
	ID                              int64
	Expires                         time.Time
	URL, ReturnToken, State, Ticket string
}

func (b *Bridge) save(ctx context.Context, key string, h hop) error {
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	value, err := b.box.Seal(string(raw))
	if err != nil {
		return err
	}
	ttl := time.Until(h.Expires)
	if ttl <= 0 {
		return ErrState
	}
	if err = b.cache.Set(ctx, key, value, ttl); err != nil {
		return ErrNotReady
	}
	return nil
}

func (b *Bridge) take(ctx context.Context, key string) (hop, error) {
	value, ok, err := b.cache.GetDel(ctx, key)
	if err != nil {
		return hop{}, ErrNotReady
	}
	if !ok {
		return hop{}, ErrState
	}
	raw, err := b.box.Open(value)
	if err != nil {
		return hop{}, err
	}
	var h hop
	if json.Unmarshal([]byte(raw), &h) != nil || !time.Now().Before(h.Expires) {
		return hop{}, ErrState
	}
	return h, nil
}

func (b *Bridge) Prepare(ctx context.Context, actor Actor, origin string, result StartResult) (string, error) {
	u, err := url.Parse(result.URL)
	if err != nil || u.Scheme != "https" || u.Host != "mp.weixin.qq.com" {
		return "", ErrOrigin
	}
	q := u.Query()
	redirect, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || redirect.Query().Get("state") == "" {
		return "", ErrState
	}
	h := hop{Actor: actor, ID: result.Attempt.ID, Expires: result.Attempt.ExpiresAt, State: redirect.Query().Get("state")}
	h.ReturnToken = rand.Text()
	q.Set("redirect_uri", origin+ReturnPath+"?state="+h.ReturnToken)
	u.RawQuery = q.Encode()
	h.URL = u.String()
	token := rand.Text()
	if err = b.save(ctx, bridgePrefix+"launch:"+token, h); err != nil {
		return "", err
	}
	return origin + LaunchPath + "?state=" + token, nil
}

func (b *Bridge) Launch(ctx context.Context, token string) (string, error) {
	h, err := b.take(ctx, bridgePrefix+"launch:"+token)
	if err != nil {
		return "", err
	}
	target := h.URL
	h.URL = ""
	if err = b.save(ctx, bridgePrefix+"return:"+h.ReturnToken, h); err != nil {
		return "", err
	}
	return target, nil
}

func resumeKey(actor Actor, id int64) string {
	return fmt.Sprintf("%sresume:%t:%d:%d:%d:%d", bridgePrefix, actor.Platform, actor.TenantID, actor.AccountID, actor.SessionVersion, id)
}

func (b *Bridge) Receive(ctx context.Context, token, ticket string) error {
	if ticket == "" || len(ticket) > 2048 {
		return ErrState
	}
	h, err := b.take(ctx, bridgePrefix+"return:"+token)
	if err != nil {
		return err
	}
	h.Ticket = ticket
	return b.save(ctx, resumeKey(h.Actor, h.ID), h)
}

func (b *Bridge) Ready(ctx context.Context, actor Actor, id int64) (bool, error) {
	_, ok, err := b.cache.Get(ctx, resumeKey(actor, id))
	if err != nil {
		return false, ErrNotReady
	}
	return ok, nil
}

func (b *Bridge) Take(ctx context.Context, actor Actor, id int64) (string, string, error) {
	h, err := b.take(ctx, resumeKey(actor, id))
	if err != nil {
		return "", "", err
	}
	if h.Actor != actor || h.ID != id {
		return "", "", ErrState
	}
	return h.State, h.Ticket, nil
}
