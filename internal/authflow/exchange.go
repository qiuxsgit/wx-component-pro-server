package authflow

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func authCodeKey(code string) string {
	return fmt.Sprintf("wxcp:authcode:%x", sha256.Sum256([]byte(code)))
}

// ReserveClaim consumes the browser claim while keeping the signed callback's exchange memo readable.
func ReserveClaim(ctx context.Context, mc cache.Cache, code string) error {
	reserved, err := mc.SetNX(ctx, authCodeKey(code)+":claimed", "1", claimTTL)
	if err != nil {
		return fmt.Errorf("保留授权认领标记: %w", err)
	}
	if !reserved {
		return ErrInvalidState
	}
	return nil
}

// Exchange serializes WeChat's single-use code across callbacks and browser claims.
func (s *Service) Exchange(ctx context.Context, code string) (string, error) {
	return s.exchange(ctx, code, false, "")
}

var errUnexpectedAppID = errors.New("authflow: 授权方与注册结果不一致")

// ExchangeExpected verifies the registered app before persisting new credentials.
func (s *Service) ExchangeExpected(ctx context.Context, code, expectedAppID string) (string, error) {
	if expectedAppID == "" {
		return "", errUnexpectedAppID
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	return s.exchange(ctx, code, false, expectedAppID)
}

func checkExchangedApp(app, expectedAppID string) (string, error) {
	if expectedAppID != "" && app != expectedAppID {
		return "", errUnexpectedAppID
	}
	return app, nil
}

func (s *Service) exchange(ctx context.Context, code string, allowEventFallback bool, expectedAppID string) (string, error) {
	key := authCodeKey(code)
	lock := key + ":lock"
	owner := randomToken()
	var deadline time.Time
	var locked bool
	for {
		app, hit, err := s.mc.Get(ctx, key)
		if hit && err == nil {
			return checkExchangedApp(app, expectedAppID)
		}
		deadline = time.Now().Add(20 * time.Second)
		if err == nil {
			locked, err = s.mc.SetNX(ctx, lock, owner, 30*time.Second)
		}
		if err != nil {
			if expectedAppID != "" {
				select {
				case <-ctx.Done():
					return "", ctx.Err()
				case <-time.After(50 * time.Millisecond):
					continue
				}
			}
			if !allowEventFallback {
				return "", err
			}
			// The callback pipeline has already persisted and deduplicated this signed event.
			// Keep its DB fallback when Redis is unavailable before any competing holder is seen.
			s.logger.Warn("授权事件缓存不可用，按已登记的微信事件继续兑换")
			deadline = time.Now().Add(20 * time.Second)
			break
		}
		if locked {
			break
		}
		// A known holder could already be consuming this code. Only a confirmed cache miss under our lock is safe now.
		allowEventFallback = false
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	// A disconnect must not interrupt refresh-token persistence once WeChat consumes the code.
	parent := context.WithoutCancel(ctx)
	if expectedAppID != "" {
		parent = ctx
	}
	exchange, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	if locked {
		defer func() {
			cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer done()
			if err := s.mc.ReleaseLock(cleanup, lock, owner); err != nil {
				s.logger.Warn("释放授权兑换锁失败")
			}
		}()
		// A previous holder may have finished between the first read and the lock acquisition.
		app, ok, err := s.mc.Get(exchange, key)
		if err != nil {
			return "", err
		}
		if ok {
			return checkExchangedApp(app, expectedAppID)
		}
	}

	app, err := s.completeAuthorization(exchange, code, expectedAppID)
	if err != nil {
		// Callback failures enter the event log. WeChat may echo an invalid code in errmsg.
		var apiErr *wxopen.APIError
		if code != "" && errors.As(err, &apiErr) && strings.Contains(apiErr.ErrMsg, code) {
			return "", &wxopen.APIError{ErrCode: apiErr.ErrCode, ErrMsg: strings.ReplaceAll(apiErr.ErrMsg, code, "[redacted]")}
		}
		return "", err
	}
	// Refresh credentials already committed. Preserve the mapping even if the browser disconnected.
	save, done := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer done()
	if err := s.mc.Set(save, key, app, claimTTL); err != nil {
		s.logger.Warn("凭据已保存，写入授权码映射失败", "appid", app)
	}
	return app, nil
}
