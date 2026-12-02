package authorizer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/token"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const (
	tokenEarlyRefresh = 10 * time.Minute
	tokenLockTTL      = 30 * time.Second
)

// ErrNeedReauth 表示本地没有该授权方的 refresh_token，无法换取令牌，
// 只能让商户重新走一次授权。存量未导入时也会遇到。
var ErrNeedReauth = errors.New("authorizer: 缺少 refresh_token，需重新授权")

// ComponentTokenProvider 提供服务商令牌（换授权方令牌时要带上）。
type ComponentTokenProvider interface {
	Token(ctx context.Context) (string, error)
}

// TokenService 提供授权方级 access_token。每个授权方一台刷新状态机，按 appid 缓存复用。
type TokenService struct {
	repo           *Repository
	mc             cache.Cache
	wx             *wxopen.Client
	comp           ComponentTokenProvider
	componentAppID string
	logger         *slog.Logger

	onRefresh RefreshHook

	mu         sync.Mutex
	refreshers map[string]*token.Refresher
}

// RefreshHook 在某授权方令牌的一次真实取号结束后触发（成功与失败都触发）。
//
// 比 component.RefreshHook 多一个 appID 参数：本服务一个授权方一台状态机，
// 不带 appid 的话回调根本说不清刷的是哪个账号。
//
// 收纯函数而非 tokenaudit.Recorder，本包因此不必认识审计包 ——
// 与 token.Config.OnRefresh 同一条论证。
type RefreshHook func(appID string, expiresAt time.Time, err error)

// NewTokenService 构造服务。onRefresh 可为 nil（admin-cli 不留痕）。
func NewTokenService(repo *Repository, mc cache.Cache, wx *wxopen.Client, comp ComponentTokenProvider, componentAppID string, logger *slog.Logger, onRefresh RefreshHook) *TokenService {
	return &TokenService{
		repo:           repo,
		mc:             mc,
		wx:             wx,
		comp:           comp,
		componentAppID: componentAppID,
		logger:         logger,
		onRefresh:      onRefresh,
		refreshers:     make(map[string]*token.Refresher),
	}
}

// Token 返回指定授权方当前可用的令牌。
func (s *TokenService) Token(ctx context.Context, appID string) (string, error) {
	if appID == "" {
		return "", fmt.Errorf("authorizer.TokenService.Token: appid 为空")
	}
	return s.refresherFor(appID).Value(ctx)
}

// Invalidate 作废某授权方的缓存令牌，用于 40001 自愈。
func (s *TokenService) Invalidate(ctx context.Context, appID string) error {
	return s.refresherFor(appID).Invalidate(ctx)
}

// ForceRefresh 人工作废某授权方的令牌并立即重新取号，返回新令牌的过期时刻
// （不返回令牌本身）。
//
// 与 Invalidate 的分工：后者只清进程可见的那一份，供 40001 自愈用；本方法连
// authorizer_token.access_token 里的兜底值一起清掉，双机部署下另一台也无从
// 把坏值复活。本地没有 refresh_token 时返回 ErrNeedReauth —— 那种情况下
// 作废与重取都无从谈起，只能请商户重新授权。
func (s *TokenService) ForceRefresh(ctx context.Context, appID string) (time.Time, error) {
	if appID == "" {
		return time.Time{}, fmt.Errorf("authorizer.TokenService.ForceRefresh: appid 为空")
	}
	return s.refresherFor(appID).ForceRefresh(ctx)
}

func (s *TokenService) refresherFor(appID string) *token.Refresher {
	s.mu.Lock()
	defer s.mu.Unlock()

	if r, ok := s.refreshers[appID]; ok {
		return r
	}

	store := &authorizerTokenStore{repo: s.repo, appID: appID}
	fetch := func(ctx context.Context) (string, time.Time, error) {
		rec, err := s.repo.GetToken(ctx, appID)
		if errors.Is(err, ErrNotFound) {
			return "", time.Time{}, ErrNeedReauth
		}
		if err != nil {
			return "", time.Time{}, fmt.Errorf("authorizer.TokenService 读 refresh_token: %w", err)
		}
		if rec.RefreshToken == "" {
			return "", time.Time{}, ErrNeedReauth
		}

		compToken, err := s.comp.Token(ctx)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("authorizer.TokenService 取服务商令牌: %w", err)
		}

		at, newRT, expiresIn, err := s.wx.AuthorizerAccessToken(ctx, s.componentAppID, compToken, appID, rec.RefreshToken)
		if err != nil {
			return "", time.Time{}, err
		}

		// 微信会下发新的 refresh_token，必须覆盖落库——丢了只能让商户重新授权。
		if newRT != "" && newRT != rec.RefreshToken {
			// 微信已经把新 refresh_token 发给我们了——这一步必须完成，不能因为调用方
			// （Java）超时断连就丢掉它。若这里仍用请求 ctx：一旦 Java 在「微信已响应、
			// SaveRefreshToken 尚未执行」这个窗口超时断连，gin 会 cancel 请求 ctx，
			// SaveRefreshToken 返回 context.Canceled，微信侧已轮换的新 refresh_token
			// 就在本地丢了，只剩本地可能已失效的旧值。微信不提供查询接口，丢了只能
			// 让商户重新授权——代价远大于多等 5 秒，所以用独立 context 兜底完成落库。
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			saveErr := s.repo.SaveRefreshToken(saveCtx, appID, newRT)
			cancel()
			if saveErr != nil {
				return "", time.Time{}, fmt.Errorf("authorizer.TokenService 保存新 refresh_token: %w", saveErr)
			}
		}

		expiresAt, err := token.ExpiresAtFrom(expiresIn, token.DefaultExpirySafetyPad)
		if err != nil {
			return "", time.Time{}, fmt.Errorf("authorizer.TokenService 取号: %w", err)
		}
		return at, expiresAt, nil
	}

	r := token.New(s.mc, token.Config{
		CacheKey: "wxc:authz:token:" + appID,
		// 锁键前缀必须与数据键命名空间彻底分家（设计 §5 用的就是 wxc:lock: 前缀）：
		// 之前是 "wxc:authz:token:lock:" + appID，与缓存键共享 "wxc:authz:token:" 前缀，
		// 传 appid="lock:wxABC" 会让它的缓存键等于 wxABC 的锁键，破坏后者的刷新单飞。
		LockKey: "wxc:lock:authz:token:" + appID,
		Early:   tokenEarlyRefresh,
		LockTTL: tokenLockTTL,
		// 闭包捕获 appID：本服务一个授权方一台状态机，token.Config.OnRefresh
		// 的签名里没有 appid，只能在这里补上。
		OnRefresh: func(expiresAt time.Time, err error) {
			if s.onRefresh == nil {
				return
			}
			s.onRefresh(appID, expiresAt, err)
		},
	}, fetch, store, s.logger)

	s.refreshers[appID] = r
	return r
}

// authorizerTokenStore 把 authorizer_token 表接成 token.Store。
type authorizerTokenStore struct {
	repo  *Repository
	appID string
}

func (s *authorizerTokenStore) Load(ctx context.Context) (string, time.Time, error) {
	rec, err := s.repo.GetToken(ctx, s.appID)
	if errors.Is(err, ErrNotFound) {
		return "", time.Time{}, token.ErrNoStored
	}
	if err != nil {
		return "", time.Time{}, err
	}
	if rec.AccessToken == "" || rec.ExpiresAt == nil {
		return "", time.Time{}, token.ErrNoStored
	}
	return rec.AccessToken, *rec.ExpiresAt, nil
}

func (s *authorizerTokenStore) Save(ctx context.Context, value string, expiresAt time.Time) error {
	// 用窄方法而非全字段覆盖：全覆盖的话，读回—写回之间会与并发的 refresh_token 更新竞争，
	// 把旧值推回去。窄方法在 SQL 层面就碰不到 refresh_token。
	return s.repo.SaveAccessToken(ctx, s.appID, value, expiresAt)
}

func (s *authorizerTokenStore) Clear(ctx context.Context) error {
	// 同样是窄方法：作废 access_token 绝不能牵连不可再生的 refresh_token。
	return s.repo.ClearAccessToken(ctx, s.appID)
}
