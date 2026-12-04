// Package platformsetting 管理平台运营方可调的全局设置。单行表，预置行 id = -1。
package platformsetting

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// singletonID 是预置行的主键。负数区间留给系统预置记录，idgen 不会发出它。
const singletonID int64 = -1

// 取值上界。上界只防手滑（多打几个 0），不是业务策略。
const (
	MaxTenantQuota   = 1000
	MaxSMSDailyLimit = 1000000
)

var (
	// ErrMissingRow 表示预置行不在：develop.sql 没执行完整。不回退默认值 ——
	// 静默用默认值会让「平台改了设置却不生效」变成查不动的问题。
	ErrMissingRow        = errors.New("platformsetting: 缺少预置行 id=-1，先执行 sqls/develop/develop.sql")
	ErrInvalid           = errors.New("platformsetting: 取值越界")
	ErrInvalidConsoleURL = errors.New("请输入工作台的 HTTPS 站点地址，例如 https://console.example.com")
)

// NormalizeConsoleURL accepts a site origin. An empty value hides the public entry.
func NormalizeConsoleURL(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	origin := strings.TrimSuffix(value, "/")
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || strings.Contains(u.Hostname(), "*") || origin != u.Scheme+"://"+u.Host || len(origin) > 255 {
		return "", ErrInvalidConsoleURL
	}
	host := strings.ToLower(u.Hostname())
	localHTTP := u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback())
	if u.Scheme != "https" && !localHTTP {
		return "", ErrInvalidConsoleURL
	}
	return strings.ToLower(origin), nil
}

// Settings 是平台设置。
type Settings struct {
	// TenantQuotaDefault 是每个账号默认可自助创建的租户数；0 表示只能由平台代建。
	TenantQuotaDefault int
	// SMSDailyLimit 是全平台每日短信条数上限；0 表示停发。
	SMSDailyLimit int
	UpdatedAt     time.Time
}

// Validate 校验取值范围。
func (s Settings) Validate() error {
	if s.TenantQuotaDefault < 0 || s.TenantQuotaDefault > MaxTenantQuota {
		return fmt.Errorf("%w: tenant_quota_default 须在 0..%d", ErrInvalid, MaxTenantQuota)
	}
	if s.SMSDailyLimit < 0 || s.SMSDailyLimit > MaxSMSDailyLimit {
		return fmt.Errorf("%w: sms_daily_limit 须在 0..%d", ErrInvalid, MaxSMSDailyLimit)
	}
	return nil
}
