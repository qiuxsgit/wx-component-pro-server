package component

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

// Repository 只做 SQL，不含业务判断。
type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// NewRepository 构造仓储。idgen 由上层共享注入，不在此处新建。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

// Get 按服务商 appid + 种类取凭据；不存在返回 ErrNotFound。
func (r *Repository) Get(ctx context.Context, componentAppID, kind string) (*Secret, error) {
	const q = `SELECT id, component_appid, kind, value, expires_at, created_at, updated_at
		FROM component_secret WHERE component_appid = ? AND kind = ?`

	var s Secret
	err := r.db.QueryRowContext(ctx, q, componentAppID, kind).Scan(
		&s.ID, &s.ComponentAppID, &s.Kind, &s.Value, &s.ExpiresAt, &s.CreatedAt, &s.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("component.Repository.Get: %w", err)
	}
	return &s, nil
}

// Upsert 覆盖写入凭据：同一 (component_appid, kind) 只保留一行。
//
// 本项目禁止 INSERT ... ON DUPLICATE KEY UPDATE，一律先查后写：
// 存在则 UPDATE（不取号，避免每次推送都白烧一个 id），不存在才取号 INSERT。
// 并发下两个实例可能同时判定"不存在"，后到者会撞 uk_component_secret ——
// 捕获该唯一键冲突后回查并转 UPDATE，不向上报错。
func (r *Repository) Upsert(ctx context.Context, s *Secret) error {
	now := time.Now()

	existing, err := r.Get(ctx, s.ComponentAppID, s.Kind)
	switch {
	case err == nil:
		return r.update(ctx, existing, s, now)
	case !errors.Is(err, ErrNotFound):
		return fmt.Errorf("component.Repository.Upsert 查重: %w", err)
	}

	const insertQ = `INSERT INTO component_secret
		(id, component_appid, kind, value, expires_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`

	insertErr := r.ids.Insert(ctx, "component_secret", func(id int64) error {
		if _, err := r.db.ExecContext(ctx, insertQ,
			id, s.ComponentAppID, s.Kind, s.Value, s.ExpiresAt, now, now); err != nil {
			return err
		}
		s.ID = id
		s.CreatedAt = now
		s.UpdatedAt = now
		return nil
	})
	if insertErr == nil {
		return nil
	}

	// 并发插入撞唯一键：别人刚插进去，改走 UPDATE。
	// 注意判的是业务唯一键名而非裸 1062，否则会把主键冲突一起吞掉。
	if !database.IsDuplicateKey(insertErr, "uk_component_secret") {
		return fmt.Errorf("component.Repository.Upsert(%s): %w", s.Kind, insertErr)
	}
	existing, err = r.Get(ctx, s.ComponentAppID, s.Kind)
	if err != nil {
		return fmt.Errorf("component.Repository.Upsert 冲突后回查: %w", err)
	}
	return r.update(ctx, existing, s, now)
}

// ClearAccessToken 清空服务商令牌的值与过期时刻，供管理端人工作废使用。
//
// [重要] 方法名钉死 kind = access_token，不做成 ClearValue(kind) 的通用形态：
// verify_ticket 那一行的 updated_at 是「最近一次收到微信推送」的健康信号，
// platform/status 直接读它判 ticket 是否停推。给通用方法传错一个 kind
// 就会把那个信号刷成"刚刚收到"，而它恰恰是排查停推故障的唯一线索。
//
// 清值不删行：id 与 created_at 留着，下一次 Upsert 走 UPDATE 分支不必再取号。
//
// 行不存在时返回 nil —— 目标状态（库里没有可用的服务商令牌）本来就已经满足。
// 这里刻意不看 RowsAffected：驱动返回的是「已变更」而非「已匹配」行数，
// 重复清空同一行会返回 0，据此判"不存在"会误报。
func (r *Repository) ClearAccessToken(ctx context.Context, componentAppID string) error {
	const q = `UPDATE component_secret SET value = '', expires_at = NULL, updated_at = ?
		WHERE component_appid = ? AND kind = ?`

	if _, err := r.db.ExecContext(ctx, q, time.Now(), componentAppID, KindAccessToken); err != nil {
		return fmt.Errorf("component.Repository.ClearAccessToken: %w", err)
	}
	return nil
}

// update 原地更新已存在的凭据行：不换行、不改 id、不取号。
func (r *Repository) update(ctx context.Context, existing, s *Secret, now time.Time) error {
	const q = `UPDATE component_secret SET value = ?, expires_at = ?, updated_at = ? WHERE id = ?`

	if _, err := r.db.ExecContext(ctx, q, s.Value, s.ExpiresAt, now, existing.ID); err != nil {
		return fmt.Errorf("component.Repository.update(%d): %w", existing.ID, err)
	}
	s.ID = existing.ID
	s.CreatedAt = existing.CreatedAt
	s.UpdatedAt = now
	return nil
}
