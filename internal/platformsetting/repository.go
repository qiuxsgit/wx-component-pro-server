package platformsetting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Repository 只做 SQL。
type Repository struct {
	db *sql.DB
}

// NewRepository 构造仓储。单行表不取号，不需要 idgen。
func NewRepository(db *sql.DB) *Repository {
	return &Repository{db: db}
}

// Get 读预置行；不在返回 ErrMissingRow。
func (r *Repository) Get(ctx context.Context) (*Settings, error) {
	const q = `SELECT tenant_quota_default, sms_daily_limit, updated_at FROM platform_setting WHERE id = ?`

	var s Settings
	err := r.db.QueryRowContext(ctx, q, singletonID).Scan(&s.TenantQuotaDefault, &s.SMSDailyLimit, &s.UpdatedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrMissingRow
	case err != nil:
		return nil, fmt.Errorf("platformsetting.Repository.Get: %w", err)
	}
	return &s, nil
}

// Update 校验后覆盖预置行。
//
// 先 Get 确认行在，再 UPDATE：本项目禁止用 RowsAffected 判断「不存在」
// （值没变时 MySQL 报 0 行变更）。
func (r *Repository) Update(ctx context.Context, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if _, err := r.Get(ctx); err != nil {
		return err
	}
	const q = `UPDATE platform_setting SET tenant_quota_default = ?, sms_daily_limit = ?, updated_at = ? WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, s.TenantQuotaDefault, s.SMSDailyLimit, time.Now(), singletonID); err != nil {
		return fmt.Errorf("platformsetting.Repository.Update: %w", err)
	}
	return nil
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
