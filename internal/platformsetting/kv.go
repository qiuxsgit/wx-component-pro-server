package platformsetting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	KeyShowAgencyAds        = "show_agency_ads"
	KeyMPFilingPhone        = "mp_filing_phone"
	KeyTenantQuotaDefault   = "tenant_quota_default"
	KeySMSDailyLimit        = "sms_daily_limit"
	KeyPlatformName         = "platform_name"
	KeyPlatformBaseURL      = "platform_base_url"
	KeyToAPIsCallbackURL    = "toapis_callback_url"
	KeyWeChatCallbackOrigin = "wechat_callback_origin"
)

var ErrSettingNotFound = errors.New("系统设置项不存在")

const maxConfigValueBytes = 65535 // MySQL TEXT

// Setting 是系统设置界面的单行视图。
type Setting struct {
	Key        string  `json:"key"`
	Value      *string `json:"value,omitempty"`
	Remark     string  `json:"remark"`
	Secret     bool    `json:"secret"`
	Configured bool    `json:"configured"`
}

func viewSetting(key, value, remark string) Setting {
	return Setting{Key: key, Remark: remark, Value: &value, Configured: value != ""}
}

func (r *Repository) ListSettings(ctx context.Context) ([]Setting, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT config_key, COALESCE(config_value, ''), remark FROM system_config
		WHERE singleton IS NULL AND config_key<>? AND LEFT(config_key,4)<>'gfs_' ORDER BY config_key`, KeyToAPIsCallbackURL)
	if err != nil {
		return nil, fmt.Errorf("读取系统设置列表: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	items := make([]Setting, 0)
	for rows.Next() {
		var key, value, remark string
		if err := rows.Scan(&key, &value, &remark); err != nil {
			return nil, fmt.Errorf("读取系统设置行: %w", err)
		}
		items = append(items, viewSetting(key, value, remark))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历系统设置列表: %w", err)
	}
	return items, nil
}

func (r *Repository) UpdateSetting(ctx context.Context, key string, value *string, remark string) (Setting, error) {
	if k := strings.ToLower(strings.TrimSpace(key)); k == KeyToAPIsCallbackURL || strings.HasPrefix(k, "gfs_") {
		return Setting{}, ErrSettingNotFound
	}
	if key == KeyPlatformBaseURL && value != nil {
		normalized, err := normalizePlatformBaseURL(ctx, *value, r.resolver)
		if err != nil {
			return Setting{}, err
		}
		value = &normalized
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Setting{}, fmt.Errorf("开始系统设置事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后事务已关闭。
	if (key == KeyConsoleOrigin || key == KeyOAConsoleOrigin || key == KeyOAAuthOrigin) && value != nil {
		normalized, err := normalizeSettingValue(key, *value)
		if err != nil {
			return Setting{}, err
		}
		if err := validateConsoleChange(ctx, tx, key, normalized); err != nil {
			return Setting{}, err
		}
		value = &normalized
	}
	var id int64
	var stored string
	err = tx.QueryRowContext(ctx, `SELECT id, COALESCE(config_value, '') FROM system_config
		WHERE singleton IS NULL AND config_key=? AND LEFT(config_key,4)<>'gfs_' FOR UPDATE`, key).Scan(&id, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return Setting{}, ErrSettingNotFound
	}
	if err != nil {
		return Setting{}, fmt.Errorf("读取待更新的系统设置: %w", err)
	}
	if utf8.RuneCountInString(remark) > 500 {
		return Setting{}, fmt.Errorf("%w: 备注最多 500 个字符", ErrInvalid)
	}
	if value != nil {
		stored, err = normalizeSettingValue(key, *value)
		if err != nil {
			return Setting{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE system_config SET config_value=?, remark=?, updated_at=NOW(6) WHERE id=?`, stored, remark, id); err != nil {
		return Setting{}, fmt.Errorf("更新系统设置: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Setting{}, fmt.Errorf("提交系统设置: %w", err)
	}
	return viewSetting(key, stored, remark), nil
}

// NormalizePlatformName 也用于官网设置；空值恢复站点默认名称。
func NormalizePlatformName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if utf8.RuneCountInString(value) > 60 {
		return "", fmt.Errorf("%w: 平台名称最多 60 个字符", ErrInvalid)
	}
	return value, nil
}

func NormalizeWeChatCallbackOrigin(value string) (string, error) {
	origin, err := normalizeSiteOrigin(value, true)
	if err != nil {
		return "", fmt.Errorf("%w: 请填写微信回调的 HTTPS 根地址，不含路径、查询参数或片段", ErrInvalid)
	}
	return origin, nil
}

var filingPhoneRE = regexp.MustCompile(`^\+?[0-9]([0-9 -]{5,18})[0-9]$`)

func (r *Repository) MPFilingPhone(ctx context.Context) (string, error) {
	var value string
	err := r.db.QueryRowContext(ctx, "SELECT COALESCE(config_value,'') FROM system_config WHERE singleton IS NULL AND config_key=?", KeyMPFilingPhone).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return normalizeSettingValue(KeyMPFilingPhone, value)
}

func normalizeSettingValue(key, value string) (string, error) {
	switch key {
	case KeyShowAgencyAds:
		if value != "0" && value != "1" {
			return "", fmt.Errorf("%w: 请选择显示或隐藏代运营收益入口", ErrInvalid)
		}
		return value, nil
	case KeyTenantQuotaDefault, KeySMSDailyLimit:
		n, err := ParseQuotaValue(key, strings.TrimSpace(value))
		if err != nil {
			return "", err
		}
		return strconv.Itoa(n), nil
	case KeyMPFilingPhone:
		value = strings.TrimSpace(value)
		if value != "" && (!filingPhoneRE.MatchString(value) || len(strings.NewReplacer("-", "", " ", "", "+", "").Replace(value)) < 7) {
			return "", fmt.Errorf("%w: 请填写服务商联系电话", ErrInvalid)
		}
		return value, nil
	case KeyPlatformName:
		return NormalizePlatformName(value)
	case KeyPublicOrigins:
		return normalizePublicOrigins(value)
	case KeyWeChatCallbackOrigin:
		return NormalizeWeChatCallbackOrigin(value)
	case KeyIntegrationOrigin:
		origin, err := normalizeSiteOrigin(value, true)
		if err != nil {
			return "", fmt.Errorf("%w: 请填写服务商接口的 HTTPS 根地址，不含路径、查询参数或片段", ErrInvalid)
		}
		return origin, nil
	case KeyOAAuthOrigin:
		origin, err := normalizeSiteOrigin(value, true)
		if err != nil {
			return "", fmt.Errorf("%w: 请填写公众号网页授权的 HTTPS 根地址", ErrInvalid)
		}
		return origin, nil
	case KeyConsoleOrigin, KeyOAConsoleOrigin, KeyProjectMCPOrigin:
		origin, err := NormalizeConsoleURL(value)
		if err != nil || key == KeyOAConsoleOrigin && origin != "" && consoleSite(origin) == "" {
			return "", fmt.Errorf("%w: 请填写有效的 HTTPS 站点地址", ErrInvalid)
		}
		return origin, nil
	case KeyRedirectHosts:
		return normalizeHosts(value)
	case KeyPlatformBaseURL:
		return value, nil
	}
	if len(value) > maxConfigValueBytes {
		return "", fmt.Errorf("%w: 配置值过长", ErrInvalid)
	}
	return value, nil
}

// ParseQuotaValue 校验 KV 中的额度，包括回滚前已经保存的值。
func ParseQuotaValue(key, value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%w: %s 须为整数", ErrInvalid, key)
	}
	switch key {
	case KeyTenantQuotaDefault:
		err = validateQuota(key, n, MaxTenantQuota)
	case KeySMSDailyLimit:
		err = validateQuota(key, n, MaxSMSDailyLimit)
	default:
		err = ErrSettingNotFound
	}
	return n, err
}

func (r *Repository) AgencyAdsEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := r.db.QueryRowContext(ctx, `SELECT config_value='1' FROM system_config WHERE singleton IS NULL AND config_key=?`, KeyShowAgencyAds).Scan(&enabled)
	return enabled, err
}
