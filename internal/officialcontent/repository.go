package officialcontent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/go-sql-driver/mysql"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository { return &Repository{db, ids} }

func (r *Repository) create(ctx context.Context, job *PublishJob) error {
	id, err := r.ids.Next(ctx, "official_publish_job")
	if err != nil {
		return err
	}
	job.ID = id
	payload, err := json.Marshal(job)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // No-op after commit.
	if job.PlatformDraftID != 0 {
		state, _ := platformPublishState(job)
		changed, err := tx.ExecContext(ctx, `UPDATE official_platform_draft SET wechat_state=?,publish_job_id=?
			WHERE tenant_id=? AND appid=? AND id=? AND version=? AND pushed_version=version AND locked=0
			AND wechat_state IN ('pushed','publish_failed') AND wechat_media_id=?`,
			state, job.ID, job.tenantID, job.appID, job.PlatformDraftID, job.PlatformRevision, job.MediaID)
		if err != nil {
			return err
		}
		count, err := changed.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return ErrRevision
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO official_publish_job
		(id, tenant_id, appid, draft_revision, active_draft_hash, status, submitted_at, payload)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, job.tenantID, job.appID, job.revision, revision(job.MediaID), job.Status, job.SubmittedAt.UTC(), payload)
	var duplicate *mysql.MySQLError
	if errors.As(err, &duplicate) && duplicate.Number == 1062 {
		return ErrDraftBusy
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

type jobScanner interface{ Scan(...any) error }

const jobColumns = "tenant_id, appid, draft_revision, version, payload"

func scanJob(row jobScanner) (PublishJob, error) {
	var job PublishJob
	var payload []byte
	err := row.Scan(&job.tenantID, &job.appID, &job.revision, &job.version, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return job, ErrNotFound
	}
	if err != nil {
		return job, err
	}
	return job, json.Unmarshal(payload, &job)
}

func (r *Repository) active(ctx context.Context, appID, mediaID string) (PublishJob, error) {
	return scanJob(r.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM official_publish_job WHERE appid=? AND active_draft_hash=?", appID, revision(mediaID)))
}

func (r *Repository) succeeded(ctx context.Context, scope Scope, version string) (PublishJob, error) {
	return scanJob(r.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM official_publish_job WHERE tenant_id=? AND appid=? AND draft_revision=? AND status='succeeded' ORDER BY id DESC LIMIT 1", scope.TenantID, scope.AppID, version))
}

func (r *Repository) get(ctx context.Context, scope Scope, id int64) (PublishJob, error) {
	return scanJob(r.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM official_publish_job WHERE tenant_id=? AND appid=? AND id=?", scope.TenantID, scope.AppID, id))
}

func (r *Repository) byPublishID(ctx context.Context, appID, publishID string) (PublishJob, error) {
	return scanJob(r.db.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM official_publish_job WHERE appid=? AND publish_id=?", appID, publishID))
}

func (r *Repository) save(ctx context.Context, job *PublishJob) (bool, error) {
	payload, err := json.Marshal(job)
	if err != nil {
		return false, err
	}
	var slot, publishID any
	if job.Status == "submitting" || job.Status == "processing" || job.Status == "unknown" && job.ResolvedAt == nil {
		slot = revision(job.MediaID)
	}
	if job.PublishID != "" {
		publishID = job.PublishID
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback() //nolint:errcheck // No-op after commit.
	result, err := tx.ExecContext(ctx, `UPDATE official_publish_job SET status=?, payload=?, publish_id=?, active_draft_hash=?, version=version+1
		WHERE id=? AND version=?`, job.Status, payload, publishID, slot, job.ID, job.version)
	if err != nil {
		return false, err
	}
	// A version match always changes the row because the UPDATE increments version.
	n, err := result.RowsAffected()
	if n != 1 || err != nil {
		return false, err
	}
	if job.PlatformDraftID != 0 {
		state, locked := platformPublishState(job)
		_, err = tx.ExecContext(ctx, `UPDATE official_platform_draft SET wechat_state=?,locked=locked OR ?
			WHERE tenant_id=? AND appid=? AND id=? AND (publish_job_id=? OR (? AND wechat_media_id=?))`,
			state, locked, job.tenantID, job.appID, job.PlatformDraftID, job.ID, locked, job.MediaID)
		if err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	job.version++
	return true, nil
}

func (r *Repository) list(ctx context.Context, scope Scope, offset, count int) ([]PublishJob, int, error) {
	const predicate = " FROM official_publish_job WHERE tenant_id=? AND appid=?"
	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*)"+predicate, scope.TenantID, scope.AppID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := r.db.QueryContext(ctx, "SELECT "+jobColumns+predicate+" ORDER BY submitted_at DESC, id DESC LIMIT ? OFFSET ?", scope.TenantID, scope.AppID, count, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck // Rows.Err reports iteration errors.
	jobs := make([]PublishJob, 0, count)
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, 0, err
		}
		for _, article := range job.Articles {
			delete(article, "content")
		}
		jobs = append(jobs, job)
	}
	return jobs, total, rows.Err()
}
