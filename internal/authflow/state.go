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
	TenantID       *int64 `json:"tenant_id"`
	ActorType      int    `json:"actor_type"`
	ActorID        int64  `json:"actor_id"`
	ExpectedAppID  string `json:"expected_appid,omitempty"`
	SessionVersion int64  `json:"session_version,omitempty"`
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
	state := randomToken()
	if actor.ActorType == oplog.ActorTenant {
		if (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Hostname() == "" || !slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, u.Hostname()) }) {
			return "", ErrInvalidRedirect
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil {
			return "", ErrInvalidRedirect
		}
		q.Set("state", state)
		u.RawQuery = q.Encode()
	} else {
		u.RawQuery = platformStateQuery(u.RawQuery, state)
	}
	encoded, err := json.Marshal(actor)
	if err != nil {
		return "", err
	}
	if err := mc.Set(ctx, "wxcp:authstate:"+state, string(encoded), claimTTL); err != nil {
		// Redis.Set errors can include the full key (and therefore the state).
		return "", errors.New("写入授权状态缓存失败")
	}
	return u.String(), nil
}

// Only the state parameter belongs to us. Keep the platform redirect's other
// query fields byte-for-byte, including repeated keys and literal semicolons.
func platformStateQuery(query, state string) string {
	field := "state=" + state
	if query == "" {
		return field
	}
	parts := strings.Split(query, "&")
	parts = slices.DeleteFunc(parts, func(part string) bool {
		name, _, _ := strings.Cut(part, "=")
		key, err := url.QueryUnescape(name)
		return err == nil && key == "state"
	})
	return strings.Join(append(parts, field), "&")
}

func takeState(ctx context.Context, mc cache.Cache, state string, actorType int, actorID int64) (Identity, error) {
	raw, ok, err := mc.GetDel(ctx, "wxcp:authstate:"+state)
	if err != nil {
		return Identity{}, errors.New("读取授权状态缓存失败")
	}
	var stored Identity
	if !ok || json.Unmarshal([]byte(raw), &stored) != nil || stored.ActorType != actorType || stored.ActorID != actorID {
		return Identity{}, ErrInvalidState
	}
	return stored, nil
}

// ConsumeClaimState returns the expected account bound by the server when
// issuing a registration-specific link. Generic authorizations have no target.
func ConsumeClaimState(ctx context.Context, mc cache.Cache, state string, actor Identity) (string, error) {
	stored, err := takeState(ctx, mc, state, actor.ActorType, actor.ActorID)
	if err != nil {
		return "", err
	}
	tid := stored.TenantID
	if (tid == nil) != (actor.TenantID == nil) || (tid != nil && *tid != *actor.TenantID) {
		return "", ErrInvalidState
	}
	if stored.ExpectedAppID != "" && stored.SessionVersion != actor.SessionVersion {
		return "", ErrInvalidState
	}
	return stored.ExpectedAppID, nil
}

func ConsumeState(ctx context.Context, mc cache.Cache, state string, actor Identity) error {
	expected, err := ConsumeClaimState(ctx, mc, state, actor)
	if expected != actor.ExpectedAppID {
		return ErrInvalidState
	}
	return err
}

// ConsumePlatformState obtains the tenant selected by the same administrator when creating the link.
func ConsumePlatformState(ctx context.Context, mc cache.Cache, state string, actorID int64) (*int64, error) {
	stored, err := takeState(ctx, mc, state, oplog.ActorPlatform, actorID)
	return stored.TenantID, err
}
