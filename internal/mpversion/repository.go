package mpversion

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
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
	stage, audit_id, audit_reason, audit_screenshot, note, auto_release, auto_release_status, auto_release_error,
	committed_at, audited_at, released_at, created_at, updated_at,
	audit_evidence_id, audit_tenant_id, audit_bound_at, audit_submitted_at, audit_screenshot_unverified`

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
		&v.Stage, &v.AuditID, &reason, &v.AuditScreenshot, &v.Note, &v.AutoRelease, &v.AutoReleaseStatus, &v.AutoReleaseError,
		&v.CommittedAt, &v.AuditedAt, &v.ReleasedAt, &v.CreatedAt, &v.UpdatedAt,
		&v.AuditEvidenceID, &v.AuditTenantID, &v.AuditBoundAt, &v.AuditSubmittedAt, &v.AuditScreenshotUnverified,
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
	const q = `INSERT INTO mp_version (` + versionColumns + `)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	if v.AutoReleaseStatus == "" {
		v.AutoReleaseStatus = AutoNone
	}
	now := time.Now()
	err := r.ids.Insert(ctx, "mp_version", func(id int64) error {
		if _, err := r.db.ExecContext(ctx, q,
			id, v.AuthorizerAppID, v.TemplateID, v.UserVersion, v.UserDesc, v.ExtJSON,
			v.Stage, v.AuditID, v.AuditReason, v.AuditScreenshot, v.Note, v.AutoRelease, v.AutoReleaseStatus, v.AutoReleaseError,
			v.CommittedAt, v.AuditedAt, v.ReleasedAt, now, now,
			v.AuditEvidenceID, v.AuditTenantID, v.AuditBoundAt, v.AuditSubmittedAt, v.AuditScreenshotUnverified); err != nil {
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
		audit_screenshot = ?, note = ?, auto_release=?, auto_release_status=?, auto_release_error=?, user_version = ?, user_desc = ?,
		committed_at = ?, audited_at = ?, released_at = ?, updated_at = ?,
		audit_evidence_id = ?, audit_tenant_id = ?, audit_bound_at = ?, audit_submitted_at = ?, audit_screenshot_unverified = ?
		WHERE id = ?`

	now := time.Now()
	if _, err := r.db.ExecContext(ctx, q,
		v.Stage, v.AuditID, v.AuditReason, v.AuditScreenshot, v.Note, v.AutoRelease, v.AutoReleaseStatus, v.AutoReleaseError,
		v.UserVersion, v.UserDesc,
		v.CommittedAt, v.AuditedAt, v.ReleasedAt, now,
		v.AuditEvidenceID, v.AuditTenantID, v.AuditBoundAt, v.AuditSubmittedAt, v.AuditScreenshotUnverified, v.ID); err != nil {
		return fmt.Errorf("mpversion.Repository.Update(%d): %w", v.ID, err)
	}
	v.UpdatedAt = now
	return nil
}

func (r *Repository) ByAuditID(ctx context.Context, appID string, auditID int64) (*Version, error) {
	v, err := scanVersion(r.db.QueryRowContext(ctx, "SELECT "+versionColumns+" FROM mp_version WHERE authorizer_appid=? AND audit_id=? LIMIT 1", appID, auditID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return v, err
}

// FinishAudit 只有首次推进当前审核单的请求才能发起发布。旧待发布版同时失效。
func (r *Repository) FinishAudit(ctx context.Context, v *Version) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // 提交成功后无需回滚。
	now := time.Now()
	res, err := tx.ExecContext(ctx, `UPDATE mp_version SET stage=?, audited_at=?, audit_reason=?, audit_screenshot=?,
 audit_screenshot_unverified=?, note=?, auto_release_status=?, updated_at=?
 WHERE id=? AND authorizer_appid=? AND audit_id=? AND stage='auditing' AND auto_release=?`,
		v.Stage, v.AuditedAt, v.AuditReason, v.AuditScreenshot, v.AuditScreenshotUnverified, v.Note,
		v.AutoReleaseStatus, now, v.ID, v.AuthorizerAppID, v.AuditID, v.AutoRelease)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if v.Stage == StageAuditOK {
		if _, err = tx.ExecContext(ctx, `UPDATE mp_version SET stage='audit_expired', updated_at=?,
            auto_release_error=IF(auto_release_status='running',?,auto_release_error),
            auto_release_status=IF(auto_release_status='running','failed',auto_release_status)
            WHERE authorizer_appid=? AND stage='audit_ok' AND id<>?`, now, ReleaseUnknown, v.AuthorizerAppID, v.ID); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// MarkReleased 同一事务切换线上版，避免第二次写入失败后丢失原线上记录。
func (r *Repository) MarkReleased(ctx context.Context, v *Version, note string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后已结束。
	_, err = tx.ExecContext(ctx, `UPDATE mp_version SET stage='superseded',
 note=RIGHT(CONCAT_WS('; ', NULLIF(note,''), ?), 512), updated_at=?
 WHERE authorizer_appid=? AND stage='released'`, note, v.ReleasedAt, v.AuthorizerAppID)
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE mp_version SET stage='released', released_at=?, updated_at=?, auto_release_status=?
 WHERE id=? AND authorizer_appid=? AND audit_id=? AND stage='audit_ok'`,
		v.ReleasedAt, v.ReleasedAt, v.AutoReleaseStatus, v.ID, v.AuthorizerAppID, v.AuditID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrNotFound
	}
	return tx.Commit()
}
