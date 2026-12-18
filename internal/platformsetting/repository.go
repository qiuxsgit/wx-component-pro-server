package platformsetting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

type Repository struct {
	db       *sql.DB
	box      *secretbox.Box
	resolver netIPResolver
}

func NewRepository(db *sql.DB, box *secretbox.Box) *Repository {
	return NewRepositoryWithResolver(db, box, defaultPlatformOriginResolver)
}

func NewRepositoryWithResolver(db *sql.DB, box *secretbox.Box, resolver netIPResolver) *Repository {
	return &Repository{db: db, box: box, resolver: resolver}
}

// Get 读取兼容接口的额度摘要。
func (r *Repository) Get(ctx context.Context) (*Settings, error) {
	const q = `SELECT tenant.config_value, sms.config_value, GREATEST(tenant.updated_at, sms.updated_at)
		FROM system_config tenant CROSS JOIN system_config sms
		WHERE tenant.config_key=? AND sms.config_key=? AND tenant.singleton IS NULL AND sms.singleton IS NULL`
	var s Settings
	var quota, limit string
	if err := r.db.QueryRowContext(ctx, q, KeyTenantQuotaDefault, KeySMSDailyLimit).Scan(&quota, &limit, &s.UpdatedAt); err != nil {
		return nil, fmt.Errorf("读取平台额度，确认已执行 admin-cli migrate-platform-settings: %w", err)
	}
	var err error
	s.TenantQuotaDefault, err = ParseQuotaValue(KeyTenantQuotaDefault, quota)
	if err != nil {
		return nil, err
	}
	s.SMSDailyLimit, err = ParseQuotaValue(KeySMSDailyLimit, limit)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// Update 保留兼容接口一次原子设置两个额度的行为。
func (r *Repository) Update(ctx context.Context, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始额度更新事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后事务已关闭。
	for _, update := range []struct {
		key   string
		value int
	}{{KeyTenantQuotaDefault, s.TenantQuotaDefault}, {KeySMSDailyLimit, s.SMSDailyLimit}} {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM system_config
			WHERE singleton IS NULL AND config_key=? FOR UPDATE`, update.key).Scan(&id); err != nil {
			return fmt.Errorf("读取平台额度 %s，确认已执行 admin-cli migrate-platform-settings: %w", update.key, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE system_config SET config_value=?, updated_at=NOW(6) WHERE id=?`, strconv.Itoa(update.value), id); err != nil {
			return fmt.Errorf("更新平台额度 %s: %w", update.key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交平台额度更新: %w", err)
	}
	return nil
}

func (r *Repository) TenantQuotaDefault(ctx context.Context) (int, error) {
	return r.quota(ctx, KeyTenantQuotaDefault)
}

func (r *Repository) SMSDailyLimit(ctx context.Context) (int, error) {
	return r.quota(ctx, KeySMSDailyLimit)
}

func (r *Repository) quota(ctx context.Context, key string) (int, error) {
	var value string
	if err := r.db.QueryRowContext(ctx, `SELECT config_value FROM system_config WHERE singleton IS NULL AND config_key=?`, key).Scan(&value); err != nil {
		return 0, fmt.Errorf("读取平台额度 %s，确认已执行 admin-cli migrate-platform-settings: %w", key, err)
	}
	return ParseQuotaValue(key, value)
}

func (r *Repository) PlatformBaseURL(ctx context.Context) (string, error) {
	var value string
	if err := r.db.QueryRowContext(ctx, `SELECT COALESCE(config_value, '') FROM system_config WHERE singleton IS NULL AND config_key=?`, KeyPlatformBaseURL).Scan(&value); err != nil {
		return "", fmt.Errorf("platformsetting.Repository.PlatformBaseURL: %w", err)
	}
	return value, nil
}

func (r *Repository) ToAPIsCallback(ctx context.Context, configured bool) (string, error) {
	if !configured {
		return "", nil
	}
	var callback string
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(config_value, '') FROM system_config
		WHERE singleton IS NULL AND config_key=?`, KeyToAPIsCallbackURL).Scan(&callback)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("读取 ToAPIs 回调地址: %w", err)
	}
	if callback != "" {
		return callback, nil
	}
	origin, err := r.PlatformBaseURL(ctx)
	return ToAPIsCallbackURL(origin, configured), err
}

func (r *Repository) ConsoleURL(ctx context.Context) (string, error) {
	var value string
	err := r.db.QueryRowContext(ctx, `SELECT console_url FROM platform_setting WHERE id = ?`, singletonID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrMissingRow
	}
	if err != nil {
		return "", fmt.Errorf("platformsetting.Repository.ConsoleURL: %w", err)
	}
	return value, nil
}

func (r *Repository) UpdateConsoleURL(ctx context.Context, value string) (string, error) {
	origin, err := NormalizeConsoleURL(value)
	if err != nil {
		return "", err
	}
	if _, err := r.ConsoleURL(ctx); err != nil {
		return "", err
	}
	const q = `UPDATE platform_setting SET console_url = ?, updated_at = ? WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, origin, time.Now(), singletonID); err != nil {
		return "", fmt.Errorf("platformsetting.Repository.UpdateConsoleURL: %w", err)
	}
	return origin, nil
}
