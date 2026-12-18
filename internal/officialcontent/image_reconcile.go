package officialcontent

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type ImageReconcileStats struct {
	Processed int `json:"processed"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Pending   int `json:"pending"`
	Skipped   int `json:"skipped"`
}

type ToAPIsImageQuerier func(context.Context, int64, string, []byte, string) (oaedit.ToAPIsImageTask, error)

type imageReconcileItem struct {
	id, provider, actor          int64
	providerName, model          string
	base, status, task, upstream string
	digest                       []byte
}

// Reconcile advances jobs by querying their original connection. It never submits new upstream work.
func (j ImageJobs) Reconcile(ctx context.Context, limit int) (ImageReconcileStats, error) {
	var stats ImageReconcileStats
	if limit < 1 || limit > 100 {
		return stats, InputError("limit 须为 1 至 100")
	}
	ctx, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	r := j.Content.Jobs
	batch, err := r.dueImageAttempts(ctx, limit)
	if err != nil {
		return stats, err
	}
	for _, item := range batch {
		if ctx.Err() != nil {
			break
		}
		// The conditional write advances a due row so concurrent ops callers cannot query it twice.
		res, err := r.db.ExecContext(ctx, `UPDATE official_image_job_attempt SET next_poll_at=DATE_ADD(NOW(3),INTERVAL 60 SECOND),
			last_polled_at=NOW(3) WHERE id=? AND status=? AND (next_poll_at IS NULL OR next_poll_at<=NOW(3))`, item.id, item.status)
		if err != nil {
			return stats, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return stats, err
		}
		if n == 0 {
			stats.Skipped++
			continue
		}
		stats.Processed++
		state, err := j.reconcileImage(ctx, item)
		if err != nil {
			slog.WarnContext(ctx, "图片任务补偿未完成", "attempt_id", item.id)
			stats.Pending++
			continue
		}
		switch state {
		case imageSucceeded:
			stats.Succeeded++
		case imageFailed:
			stats.Failed++
		default:
			stats.Pending++
		}
	}
	return stats, nil
}

func (r *Repository) dueImageAttempts(ctx context.Context, limit int) ([]imageReconcileItem, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT a.id,a.provider_id,a.base_url,a.api_key_sha256,a.status,
		COALESCE(t.task_id,''),t.toapis_status,j.actor_id,a.provider_name,a.model
		FROM official_image_job_attempt a JOIN official_image_job_toapis t ON t.attempt_id=a.id
		JOIN official_image_job j ON j.id=a.active_job_id
		WHERE a.platform='toapis' AND (a.next_poll_at IS NULL OR a.next_poll_at<=NOW(3))
		AND (a.lease_until IS NULL OR a.lease_until<=NOW(3))
		AND (j.state='settling' OR (j.state='running' AND (a.status IN ('submitted','compensation_pending')
		OR (a.status='pending' AND a.created_at<=DATE_SUB(NOW(3),INTERVAL 60 SECOND)))))
		ORDER BY (a.status='compensation_pending') DESC,a.next_poll_at,a.id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	var batch []imageReconcileItem
	for rows.Next() {
		var item imageReconcileItem
		if err := rows.Scan(&item.id, &item.provider, &item.base, &item.digest, &item.status, &item.task, &item.upstream, &item.actor, &item.providerName, &item.model); err != nil {
			return nil, err
		}
		batch = append(batch, item)
	}
	return batch, rows.Err()
}

func (j ImageJobs) reconcileImage(ctx context.Context, item imageReconcileItem) (string, error) {
	r := j.Content.Jobs
	job, tenant, app, err := r.asyncByAttempt(ctx, item.id)
	if err != nil {
		return "", err
	}
	scope := Scope{TenantID: tenant, AppID: app}
	if job.State == imageRunning {
		switch {
		case item.status == "pending":
			err = r.markAsyncSubmissionFailure(ctx, scope, job, "unknown", "图片生成提交结果待核对")
		case item.status == "compensation_pending":
			err = j.ApplyToAPIsResult(ctx, item.id, oaedit.ToAPIsImageTask{ID: item.task, State: item.upstream})
		case item.status == "submitted":
			task, receiptErr := r.toAPIsReceipt(ctx, item.id)
			if receiptErr == nil {
				err = j.ApplyToAPIsResult(ctx, item.id, task)
				break
			}
			if !errors.Is(receiptErr, sql.ErrNoRows) {
				return "", receiptErr
			}
			if j.QueryToAPIs == nil {
				break
			}
			query, stop := context.WithTimeout(ctx, 10*time.Second)
			query = j.imageAccess(query, scope, job.ID, item.actor, "query_image", oaedit.SelectedImageModel{ProviderName: item.providerName, Model: item.model})
			task, err = j.QueryToAPIs(query, item.provider, item.base, item.digest, item.task)
			stop()
			if err == nil {
				err = j.ApplyToAPIsResult(ctx, item.id, task)
			}
		}
	}
	if err != nil && !errors.Is(err, ErrRevision) {
		return "", err
	}
	job, err = j.Get(ctx, scope, job.ID)
	return job.State, err
}
