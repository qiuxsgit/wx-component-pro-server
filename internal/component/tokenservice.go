package component

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/token"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// 缓存与锁的键名。
const (
	CacheKeyAccessToken = "wxcp:comp:token"
	lockKeyAccessToken  = "wxcp:comp:token:lock"
	tokenEarlyRefresh   = 10 * time.Minute
	tokenLockTTL        = 30 * time.Second
)

// ErrTicketNotReady 表示还没收到过 component_verify_ticket。
// 服务刚上线、或微信停推时会遇到——必须让调用方明确看到，而不是返回空 token
// 让故障静默扩散到所有微信调用上。
var ErrTicketNotReady = errors.New("component: component_verify_ticket 尚未就绪")

// ticketReader 是取号所需的最小仓储能力。定义窄接口是为了让取号逻辑可单测。
type ticketReader interface {
	Get(ctx context.Context, componentAppID, kind string) (*Secret, error)
}

// componentTokenClient 是取号所需的最小微信能力。
type componentTokenClient interface {
	ComponentAccessToken(ctx context.Context, appID, appSecret, verifyTicket string) (string, int, error)
}

// newComponentTokenFetcher 组装「用最新 ticket 换服务商令牌」的取号函数。
// 抽成具名函数而非内联闭包，是为了能在无 DB、无微信的情况下单测
// 「ticket 缺失 → ErrTicketNotReady」这条关键路径。
func newComponentTokenFetcher(repo ticketReader, wx componentTokenClient, cfg config.ComponentConfig) token.Fetcher {
	return func(ctx context.Context) (string, time.Time, error) {
		// 取号前必须先拿到最新 ticket——没有 ticket 就签不出 token。
		ticket, err := repo.Get(ctx, cfg.AppID, KindVerifyTicket)
		if errors.Is(err, ErrNotFound) {
			return "", time.Time{}, ErrTicketNotReady
		}
		if err != nil {
			return "", time.Time{}, fmt.Errorf("component 取号读 ticket: %w", err)
		}
		if ticket == nil || ticket.Value == "" {
			return "", time.Time{}, ErrTicketNotReady
		}

		value, expiresIn, err := wx.ComponentAccessToken(ctx, cfg.AppID, cfg.AppSecret, ticket.Value)
		if err != nil {
			return "", time.Time{}, err
		}

		expiresAt, err := token.ExpiresAtFrom(expiresIn, token.DefaultExpirySafetyPad)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("component 取号: %w", err)
		}
		return value, expiresAt, nil
	}
}

// TokenService 提供服务商级 access_token。
type TokenService struct {
	refresher *token.Refresher
}

// componentTokenStore 把 component_secret 表接成 token.Store（持久化兜底）。
type componentTokenStore struct {
	repo  *Repository
	appID string
}

func (s *componentTokenStore) Load(ctx context.Context) (string, time.Time, error) {
	sec, err := s.repo.Get(ctx, s.appID, KindAccessToken)
	if errors.Is(err, ErrNotFound) {
		return "", time.Time{}, token.ErrNoStored
	}
	if err != nil {
		return "", time.Time{}, err
	}
	// 值为空也算"没有"：Clear 清的是值与过期时刻而非整行，
	// 只判 ExpiresAt 会让被作废的行以 ("", 零值) 的形态漏出去。
	if sec.Value == "" || sec.ExpiresAt == nil {
		return "", time.Time{}, token.ErrNoStored
	}
	return sec.Value, *sec.ExpiresAt, nil
}

func (s *componentTokenStore) Save(ctx context.Context, value string, expiresAt time.Time) error {
	exp := expiresAt
	return s.repo.Upsert(ctx, &Secret{
		ComponentAppID: s.appID,
		Kind:           KindAccessToken,
		Value:          value,
		ExpiresAt:      &exp,
	})
}

func (s *componentTokenStore) Clear(ctx context.Context) error {
	return s.repo.ClearAccessToken(ctx, s.appID)
}

// RefreshHook 在服务商令牌的一次真实取号结束后触发（成功与失败都触发）。
//
// 收纯函数而非 tokenaudit.Recorder，本包因此不必认识审计包 ——
// 与 token.Config.OnRefresh 同一条论证，也让单测能用闭包当 fake。
type RefreshHook func(expiresAt time.Time, err error)

// NewTokenService 装配服务商令牌服务。onRefresh 可为 nil（admin-cli 不留痕）。
func NewTokenService(repo *Repository, mc cache.Cache, wx *wxopen.Client, cfg config.ComponentConfig, logger *slog.Logger, onRefresh RefreshHook) *TokenService {
	return &TokenService{
		refresher: token.New(mc, token.Config{
			CacheKey:  CacheKeyAccessToken,
			LockKey:   lockKeyAccessToken,
			Early:     tokenEarlyRefresh,
			LockTTL:   tokenLockTTL,
			OnRefresh: onRefresh,
		}, newComponentTokenFetcher(repo, wx, cfg), &componentTokenStore{repo: repo, appID: cfg.AppID}, logger),
	}
}

// Token 返回当前可用的服务商令牌。
func (s *TokenService) Token(ctx context.Context) (string, error) {
	return s.refresher.Value(ctx)
}

// Invalidate 作废缓存令牌，用于微信返回 40001/42001/40014 后的自愈重试。
func (s *TokenService) Invalidate(ctx context.Context) error {
	return s.refresher.Invalidate(ctx)
}

// ForceRefresh 人工作废并立即重新取号，返回新令牌的过期时刻（不返回令牌本身）。
//
// 与 Invalidate 的分工：后者是撞上 40001 之后的自愈，只清进程可见的那一份；
// 本方法是管理端的人工入口，连 component_secret 里的兜底值一起清掉，
// 双机部署下另一台也无从把坏值复活。ticket 未就绪时返回 ErrTicketNotReady。
func (s *TokenService) ForceRefresh(ctx context.Context) (time.Time, error) {
	return s.refresher.ForceRefresh(ctx)
}

// ComponentToken 实现 wxopen.TokenProvider。
func (s *TokenService) ComponentToken(ctx context.Context) (string, error) { return s.Token(ctx) }

// InvalidateComponentToken 实现 wxopen.TokenProvider。
func (s *TokenService) InvalidateComponentToken(ctx context.Context) error { return s.Invalidate(ctx) }
