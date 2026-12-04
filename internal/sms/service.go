// Package sms 发送和校验租户账号短信验证码。
package sms

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

const (
	SceneLogin         = "login"
	SceneRegister      = "register"
	SceneResetPassword = "reset_password"

	cooldown        = time.Minute
	codeLifetime    = 5 * time.Minute
	stateTimeout    = 3 * time.Second
	phoneDailyLimit = 10
	ipHourlyLimit   = 20
)

var (
	ErrInvalidCode     = errors.New("sms: incorrect or expired code")
	ErrTooFrequent     = errors.New("sms: sending too frequently")
	ErrDailyQuota      = errors.New("sms: platform daily quota exhausted")
	ErrUnavailable     = errors.New("sms: sender is not configured")
	errSendFailed      = errors.New("sms: provider failed to send message")
	errDeliveryUnknown = errors.New("sms: provider delivery status is unknown")

	chinaTime = time.FixedZone("CST", 8*60*60)
)

// Sender 是短信供应商的发送接口。
type Sender interface {
	Send(ctx context.Context, phone, code string) error
}

type settingsReader interface {
	Get(context.Context) (*platformsetting.Settings, error)
}

type Service struct {
	cache    cache.Cache
	sender   Sender
	settings settingsReader
	logger   *slog.Logger
}

func NewService(mc cache.Cache, sender Sender, settings settingsReader, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{cache: mc, sender: sender, settings: settings, logger: logger}
}

func ValidScene(scene string) bool {
	return scene == SceneLogin || scene == SceneRegister || scene == SceneResetPassword
}

// Send 预留发送额度，供应商确认后保存验证码。
func (s *Service) Send(ctx context.Context, phone, scene, ip string) error {
	if s.sender == nil {
		return ErrUnavailable
	}
	cooldownKey := "wxcp:sms:cd:" + phone
	token := rand.Text()
	locked, err := s.cache.SetNX(ctx, cooldownKey, token, cooldown)
	if err != nil {
		return errors.New("sms: could not acquire cooldown")
	}
	if !locked {
		return ErrTooFrequent
	}
	sent := false
	defer func() {
		if !sent {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateTimeout)
			defer cancel()
			if err := s.cache.ReleaseLock(cleanupCtx, cooldownKey, token); err != nil {
				s.logger.ErrorContext(ctx, "sms: could not release cooldown")
			}
		}
	}()

	settings, err := s.settings.Get(ctx)
	if err != nil {
		return fmt.Errorf("sms: read platform settings: %w", err)
	}
	number, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return fmt.Errorf("sms: generate verification code: %w", err)
	}
	code := fmt.Sprintf("%06d", number.Int64())
	quotas := sendQuotas(time.Now(), phone, ip, settings.SMSDailyLimit)
	exceeded, err := s.cache.TakeQuota(ctx, quotas)
	if err != nil {
		return errors.New("sms: could not reserve quotas")
	}
	if exceeded == len(quotas)-1 {
		s.logger.ErrorContext(ctx, "sms: platform daily quota exhausted", "limit", settings.SMSDailyLimit)
		return ErrDailyQuota
	}
	if exceeded >= 0 {
		return ErrTooFrequent
	}

	err = s.sender.Send(ctx, phone, code)
	if errors.Is(err, errDeliveryUnknown) {
		// A timeout or unreadable response can follow a billable delivery.
		sent = true
		return err
	}
	stateCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateTimeout)
	defer cancel()
	if err != nil {
		keys := make([]string, len(quotas))
		for i, quota := range quotas {
			keys[i] = quota.Key
		}
		if err := s.cache.ReturnQuota(stateCtx, keys); err != nil {
			s.logger.ErrorContext(ctx, "sms: could not return reserved quotas")
		}
		if errors.Is(err, ErrUnavailable) {
			return ErrUnavailable
		}
		return errSendFailed
	}
	sent = true
	if err := s.cache.Set(stateCtx, codeKey(phone, scene), code+"0", codeLifetime); err != nil {
		return errors.New("sms: could not store verification code")
	}
	return nil
}

func sendQuotas(now time.Time, phone, ip string, platformLimit int) []cache.Quota {
	now = now.In(chinaTime)
	day := now.Format("20060102")
	dayEnd := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, chinaTime)
	dayTTL := dayEnd.Sub(now)
	hourTTL := now.Truncate(time.Hour).Add(time.Hour).Sub(now)
	return []cache.Quota{
		{Key: "wxcp:sms:day:" + phone + ":" + day, Limit: phoneDailyLimit, TTL: dayTTL},
		{Key: "wxcp:sms:ip:" + ip + ":" + now.Format("2006010215"), Limit: ipHourlyLimit, TTL: hourTTL},
		{Key: "wxcp:sms:total:" + day, Limit: int64(platformLimit), TTL: dayTTL},
	}
}

func codeKey(phone, scene string) string {
	return "wxcp:sms:code:" + scene + ":" + phone
}

// Verify 校验并消费正确的验证码，第五次输错也会消费验证码。
func (s *Service) Verify(ctx context.Context, phone, scene, code string) error {
	key := codeKey(phone, scene)
	for {
		current, found, err := s.cache.Get(ctx, key)
		if err != nil {
			return errors.New("sms: could not read verification code")
		}
		if !found || len(current) != 7 {
			return ErrInvalidCode
		}

		// 缓存值前六位是验证码，最后一位是已输错次数。
		correct := subtle.ConstantTimeCompare([]byte(code), []byte(current[:6])) == 1
		var next string
		if !correct && current[6] < '4' {
			next = current[:6] + string(current[6]+1)
		}
		updated, err := s.cache.CompareAndSwap(ctx, key, current, next)
		if err != nil {
			return errors.New("sms: could not update verification code")
		}
		if updated {
			if correct {
				return nil
			}
			return ErrInvalidCode
		}
	}
}
