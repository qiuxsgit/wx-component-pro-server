package mpversion

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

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

const versionColumns = `id, authorizer_appid, template_id, user_version, user_desc, ext_json,
	stage, audit_id, audit_reason, audit_screenshot, note,
	committed_at, audited_at, released_at, created_at, updated_at`

// scanner 抽掉 *sql.Row 与 *sql.Rows 的差别，两处扫描共用一份列顺序。
type scanner interface{ Scan(dest ...any) error }

func scanVersion(s scanner) (*Version, error) {
	var (
		v       Version
		extJSON sql.NullString
		reason  sql.NullString
	)
	err := s.Scan(
		&v.ID, &v.AuthorizerAppID, &v.TemplateID, &v.UserVersion, &v.UserDesc, &extJSON,
		&v.Stage, &v.AuditID, &reason, &v.AuditScreenshot, &v.Note,
		&v.CommittedAt, &v.AuditedAt, &v.ReleasedAt, &v.CreatedAt, &v.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	v.ExtJSON = extJSON.String
	v.AuditReason = reason.String
	return &v, nil
}

// Insert 取号后插入一行新的版本尝试。
func (r *Repository) Insert(ctx context.Context, v *Version) error {
	const q = `INSERT INTO mp_version
		(id, authorizer_appid, template_id, user_version, user_desc, ext_json,
		 stage, audit_id, audit_reason, audit_screenshot, note,
		 committed_at, audited_at, released_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	now := time.Now()
	err := r.ids.Insert(ctx, "mp_version", func(id int64) error {
		if _, err := r.db.ExecContext(ctx, q,
			id, v.AuthorizerAppID, v.TemplateID, v.UserVersion, v.UserDesc, v.ExtJSON,
			v.Stage, v.AuditID, v.AuditReason, v.AuditScreenshot, v.Note,
			v.CommittedAt, v.AuditedAt, v.ReleasedAt, now, now); err != nil {
			return err
		}
		v.ID = id
		v.CreatedAt = now
		v.UpdatedAt = now
		return nil
	})
	if err != nil {
		return fmt.Errorf("mpversion.Repository.Insert: %w", err)
	}
	return nil
}

// GetByID 按主键取一行；不存在返回 ErrNotFound。
func (r *Repository) GetByID(ctx context.Context, id int64) (*Version, error) {
	q := `SELECT ` + versionColumns + ` FROM mp_version WHERE id = ?`

	v, err := scanVersion(r.db.QueryRowContext(ctx, q, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mpversion.Repository.GetByID(%d): %w", id, err)
	}
	return v, nil
}

// Latest 取该 appid 最近一次 commit 的版本行 —— 也就是「体验版」槽位。
//
// [重要] 按 created_at 倒序而非 id：主键由 Redis INCR 生成，不保证单调
// （补号、跨实例都会错序），工作区规范禁止用 id 表达时间先后。
func (r *Repository) Latest(ctx context.Context, appID string) (*Version, error) {
	q := `SELECT ` + versionColumns + ` FROM mp_version
		WHERE authorizer_appid = ? ORDER BY created_at DESC LIMIT 1`

	v, err := scanVersion(r.db.QueryRowContext(ctx, q, appID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mpversion.Repository.Latest(%s): %w", appID, err)
	}
	return v, nil
}

// LatestByStage 取该 appid 在某个阶段的最新一行 —— 「审核中」与「线上版」两个槽位。
func (r *Repository) LatestByStage(ctx context.Context, appID, stage string) (*Version, error) {
	q := `SELECT ` + versionColumns + ` FROM mp_version
		WHERE authorizer_appid = ? AND stage = ? ORDER BY created_at DESC LIMIT 1`

	v, err := scanVersion(r.db.QueryRowContext(ctx, q, appID, stage))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("mpversion.Repository.LatestByStage(%s,%s): %w", appID, stage, err)
	}
	return v, nil
}

// List 分页列出该 appid 的版本流水，最新的在前。
// onlyAudited 为 true 时只列已提审过的行（审核记录页用）。
func (r *Repository) List(ctx context.Context, appID string, onlyAudited bool, limit, offset int) ([]*Version, error) {
	q := `SELECT ` + versionColumns + ` FROM mp_version WHERE authorizer_appid = ?`
	if onlyAudited {
		q += ` AND audit_id <> 0`
	}
	q += ` ORDER BY created_at DESC LIMIT ? OFFSET ?`

	rows, err := r.db.QueryContext(ctx, q, appID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("mpversion.Repository.List(%s): %w", appID, err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor

	var out []*Version
	for rows.Next() {
		v, err := scanVersion(rows)
		if err != nil {
			return nil, fmt.Errorf("mpversion.Repository.List 扫描: %w", err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("mpversion.Repository.List rows: %w", err)
	}
	return out, nil
}

// Count 统计该 appid 的版本流水条数，与 List 的过滤条件保持一致。
func (r *Repository) Count(ctx context.Context, appID string, onlyAudited bool) (int, error) {
	q := `SELECT COUNT(*) FROM mp_version WHERE authorizer_appid = ?`
	if onlyAudited {
		q += ` AND audit_id <> 0`
	}

	var n int
	if err := r.db.QueryRowContext(ctx, q, appID).Scan(&n); err != nil {
		return 0, fmt.Errorf("mpversion.Repository.Count(%s): %w", appID, err)
	}
	return n, nil
}

// Update 覆盖写可变列。
//
// [重要] 调用方必须先 GetByID / Latest 拿到整行再改再写，不能凭空构造一个只填了
// 两三个字段的 Version 传进来 —— 那会把没填的列清空。判存在性也靠先 Get，
// 不用 RowsAffected：驱动返回的是「已变更」而非「已匹配」行数，
// 原值写入会返回 0（.claude/rules/coding/database.md）。
func (r *Repository) Update(ctx context.Context, v *Version) error {
	const q = `UPDATE mp_version SET stage = ?, audit_id = ?, audit_reason = ?,
		audit_screenshot = ?, note = ?, user_version = ?, user_desc = ?,
		committed_at = ?, audited_at = ?, released_at = ?, updated_at = ?
		WHERE id = ?`

	now := time.Now()
	if _, err := r.db.ExecContext(ctx, q,
		v.Stage, v.AuditID, v.AuditReason, v.AuditScreenshot, v.Note,
		v.UserVersion, v.UserDesc,
		v.CommittedAt, v.AuditedAt, v.ReleasedAt, now, v.ID); err != nil {
		return fmt.Errorf("mpversion.Repository.Update(%d): %w", v.ID, err)
	}
	v.UpdatedAt = now
	return nil
}
