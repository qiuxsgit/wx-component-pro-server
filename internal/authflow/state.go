package authflow

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

const claimTTL = 10 * time.Minute

var (
	ErrInvalidState    = errors.New("授权链接已失效，请重新发起授权")
	ErrInvalidRedirect = errors.New("授权回跳地址无效")
)

type Identity struct {
	TenantID  *int64 `json:"tenant_id"`
	ActorType int    `json:"actor_type"`
	ActorID   int64  `json:"actor_id"`
}

func randomToken() string {
	var b [32]byte
	rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// StateRedirect preserves the caller's redirect parameters and places the one-use state inside the redirect.
func StateRedirect(ctx context.Context, mc cache.Cache, raw string, actor Identity, hosts []string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || raw == "" || strings.Contains(raw, "\\") {
		return "", ErrInvalidRedirect
	}
	if actor.ActorType == oplog.ActorTenant {
		if (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Hostname() == "" || !slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, u.Hostname()) }) {
			return "", ErrInvalidRedirect
		}
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", ErrInvalidRedirect
	}
	encoded, err := json.Marshal(actor)
	if err != nil {
		return "", err
	}
	state := randomToken()
	if err := mc.Set(ctx, "wxcp:authstate:"+state, string(encoded), claimTTL); err != nil {
		// Redis.Set errors can include the full key (and therefore the state).
		return "", errors.New("写入授权状态缓存失败")
	}
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func takeState(ctx context.Context, mc cache.Cache, state string, actorType int, actorID int64) (*int64, error) {
	raw, ok, err := mc.GetDel(ctx, "wxcp:authstate:"+state)
	if err != nil {
		return nil, err
	}
	var stored Identity
	if !ok || json.Unmarshal([]byte(raw), &stored) != nil || stored.ActorType != actorType || stored.ActorID != actorID {
		return nil, ErrInvalidState
	}
	return stored.TenantID, nil
}

func ConsumeState(ctx context.Context, mc cache.Cache, state string, actor Identity) error {
	tid, err := takeState(ctx, mc, state, actor.ActorType, actor.ActorID)
	if err != nil {
		return err
	}
	if (tid == nil) != (actor.TenantID == nil) || (tid != nil && *tid != *actor.TenantID) {
		return ErrInvalidState
	}
	return nil
}

// ConsumePlatformState obtains the tenant selected by the same administrator when creating the link.
func ConsumePlatformState(ctx context.Context, mc cache.Cache, state string, actorID int64) (*int64, error) {
	return takeState(ctx, mc, state, oplog.ActorPlatform, actorID)
}
