package authflow

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// Exchange serializes WeChat's single-use code across callbacks and browser claims.
func (s *Service) Exchange(ctx context.Context, code string) (string, error) {
	key := fmt.Sprintf("wxcp:authcode:%x", sha256.Sum256([]byte(code)))
	lock := key + ":lock"
	owner := randomToken()
	var deadline time.Time
	for {
		app, ok, err := s.mc.Get(ctx, key)
		if err != nil || ok {
			return app, err
		}
		deadline = time.Now().Add(20 * time.Second)
		locked, err := s.mc.SetNX(ctx, lock, owner, 30*time.Second)
		if err != nil {
			return "", err
		}
		if locked {
			break
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := s.mc.ReleaseLock(cleanup, lock, owner); err != nil {
			s.logger.Warn("释放授权兑换锁失败")
		}
	}()
	// A disconnect must not interrupt refresh-token persistence once WeChat consumes the code.
	exchange, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	// A previous holder may have finished between the first read and the lock acquisition.
	if app, ok, err := s.mc.Get(exchange, key); err != nil || ok {
		return app, err
	}
	app, err := s.CompleteAuthorization(exchange, code)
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
		return "", err
	}
	return app, nil
}
