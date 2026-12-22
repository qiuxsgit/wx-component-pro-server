package platformsetting

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	KeyTenantQuotaDefault   = "tenant_quota_default"
	KeySMSDailyLimit        = "sms_daily_limit"
	KeyPlatformName         = "platform_name"
	KeyGFSURL               = "gfs_url"
	KeyGFSAppID             = "gfs_app_id"
	KeyGFSAppSecret         = "gfs_app_secret"
	KeyGFSPublicReadSecret  = "gfs_public_read_secret"
	KeyPlatformBaseURL      = "platform_base_url"
	KeyToAPIsCallbackURL    = "toapis_callback_url"
	KeyWeChatCallbackOrigin = "wechat_callback_origin"
)

var ErrSettingNotFound = errors.New("系统设置项不存在")

const maxConfigValueBytes = 65535 // MySQL TEXT

// Setting 是系统设置界面的单行视图。密钥不填 Value。
type Setting struct {
	Key        string  `json:"key"`
	Value      *string `json:"value,omitempty"`
	Remark     string  `json:"remark"`
	Secret     bool    `json:"secret"`
	Configured bool    `json:"configured"`
}

func (r *Repository) viewSetting(key, value, remark, gfsURL string) Setting {
	s := Setting{Key: key, Remark: remark, Secret: secretSetting(key)}
	if s.Secret {
		s.Configured = r.openGFSSecret(value, gfsURL) != ""
		return s
	}
	s.Configured = value != ""
	s.Value = &value
	return s
}

func secretSetting(key string) bool {
	return key == KeyGFSAppSecret || key == KeyGFSPublicReadSecret
}

func (r *Repository) ListSettings(ctx context.Context) ([]Setting, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT s.config_key, COALESCE(s.config_value, ''), s.remark, COALESCE(gfs.config_value, '')
		FROM system_config s LEFT JOIN system_config gfs ON gfs.singleton IS NULL AND gfs.config_key=?
		WHERE s.singleton IS NULL AND s.config_key IS NOT NULL ORDER BY s.config_key`, KeyGFSURL)
	if err != nil {
		return nil, fmt.Errorf("读取系统设置列表: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	items := make([]Setting, 0)
	for rows.Next() {
		var key, value, remark, gfsURL string
		if err := rows.Scan(&key, &value, &remark, &gfsURL); err != nil {
			return nil, fmt.Errorf("读取系统设置行: %w", err)
		}
		items = append(items, r.viewSetting(key, value, remark, gfsURL))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历系统设置列表: %w", err)
	}
	return items, nil
}

func (r *Repository) UpdateSetting(ctx context.Context, key string, value *string, remark string) (Setting, error) {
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
		WHERE singleton IS NULL AND config_key=? FOR UPDATE`, key).Scan(&id, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return Setting{}, ErrSettingNotFound
	}
	if err != nil {
		return Setting{}, fmt.Errorf("读取待更新的系统设置: %w", err)
	}
	if utf8.RuneCountInString(remark) > 500 {
		return Setting{}, fmt.Errorf("%w: 备注最多 500 个字符", ErrInvalid)
	}
	secret := secretSetting(key)
	var gfsURL string
	if secret {
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(config_value, '') FROM system_config
			WHERE singleton IS NULL AND config_key=? FOR SHARE`, KeyGFSURL).Scan(&gfsURL)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Setting{}, fmt.Errorf("读取密钥对应的 GFS 地址: %w", err)
		}
	}
	if value != nil && (!secret || *value != "") {
		stored, err = normalizeSettingValue(key, *value)
		if err != nil {
			return Setting{}, err
		}
		if secret {
			stored, err = r.sealGFSSecret(stored, gfsURL)
			if err != nil {
				return Setting{}, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE system_config SET config_value=?, remark=?, updated_at=NOW(6) WHERE id=?`, stored, remark, id); err != nil {
		return Setting{}, fmt.Errorf("更新系统设置: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Setting{}, fmt.Errorf("提交系统设置: %w", err)
	}
	return r.viewSetting(key, stored, remark, gfsURL), nil
}

type gfsSecret struct {
	URL   string `json:"url"`
	Value string `json:"value"`
}

func (r *Repository) sealGFSSecret(value, gfsURL string) (string, error) {
	if gfsURL == "" {
		return "", fmt.Errorf("%w: 请先保存 GFS 服务地址", ErrInvalid)
	}
	plain, err := json.Marshal(gfsSecret{URL: gfsURL, Value: value})
	if err != nil {
		return "", fmt.Errorf("编码系统设置密钥: %w", err)
	}
	ciphertext, err := r.box.Seal(string(plain))
	if err != nil {
		return "", fmt.Errorf("加密系统设置密钥: %w", err)
	}
	if len(ciphertext) > maxConfigValueBytes {
		return "", fmt.Errorf("%w: 配置值过长", ErrInvalid)
	}
	return ciphertext, nil
}

// openGFSSecret 只返回为当前 GFS 地址录入的密钥。
func (r *Repository) openGFSSecret(ciphertext, currentURL string) string {
	if ciphertext == "" || currentURL == "" {
		return ""
	}
	plain, err := r.box.Open(ciphertext)
	if err != nil {
		return ""
	}
	var secret gfsSecret
	if err := json.Unmarshal([]byte(plain), &secret); err != nil || secret.URL != currentURL {
		return ""
	}
	return secret.Value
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

func normalizeSettingValue(key, value string) (string, error) {
	switch key {
	case KeyTenantQuotaDefault, KeySMSDailyLimit:
		n, err := ParseQuotaValue(key, strings.TrimSpace(value))
		if err != nil {
			return "", err
		}
		return strconv.Itoa(n), nil
	case KeyPlatformName:
		return NormalizePlatformName(value)
	case KeyPublicOrigins:
		return normalizePublicOrigins(value)
	case KeyWeChatCallbackOrigin:
		return NormalizeWeChatCallbackOrigin(value)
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
	case KeyGFSURL:
		value = strings.TrimRight(strings.TrimSpace(value), "/")
		if value == "" {
			return "", nil
		}
		u, err := url.Parse(value)
		if err != nil || u.Hostname() == "" ||
			u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(value, "#") || value != u.Scheme+"://"+u.Host {
			return "", fmt.Errorf("%w: 请输入有效的 GFS HTTPS 地址", ErrInvalid)
		}
		host := strings.ToLower(u.Hostname())
		localHTTP := u.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback())
		if u.Scheme != "https" && !localHTTP {
			return "", fmt.Errorf("%w: 请输入有效的 GFS HTTPS 地址", ErrInvalid)
		}
	case KeyPlatformBaseURL:
		return value, nil
	case KeyToAPIsCallbackURL:
		value = strings.TrimSpace(value)
		if value == "" {
			return "", nil
		}
		u, err := url.Parse(value)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
			strings.ContainsAny(value, "# \\") || strings.Contains(u.Hostname(), "*") || utf8.RuneCountInString(value) > 1024 {
			return "", fmt.Errorf("%w: 请输入有效的 ToAPIs HTTPS 回调地址，最多 1024 个字符", ErrInvalid)
		}
	case KeyGFSAppID:
		value = strings.TrimSpace(value)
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
