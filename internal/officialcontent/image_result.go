package officialcontent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

// ApplyToAPIsResult binds a receipt to the submitted task before performing I/O.
func (j ImageJobs) ApplyToAPIsResult(ctx context.Context, attemptID int64, task oaedit.ToAPIsImageTask) error {
	if attemptID <= 0 || strings.TrimSpace(task.ID) == "" {
		return ErrNotFound
	}
	terminal := task.State == "completed" || task.State == "failed" || task.State == "expired"
	if !terminal {
		return nil
	}
	r := j.Content.Jobs
	version, err := r.claimToAPIsResult(ctx, attemptID, &task)
	if err != nil || version == 0 {
		return err
	}
	defer func() {
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageJobWriteTimeout)
		defer cancel()
		if _, err := r.db.ExecContext(write, `UPDATE official_image_job_attempt SET lease_until=NULL WHERE id=? AND lease_version=?`, attemptID, version); err != nil {
			slog.ErrorContext(write, "释放生图结果租约失败", "attempt_id", attemptID)
		}
	}()
	job, tenantID, appID, err := r.asyncByAttempt(ctx, attemptID)
	if err != nil {
		return err
	}
	scope := Scope{TenantID: tenantID, AppID: appID}
	scope.Recheck = func(ctx context.Context) error { return checkImageOwner(ctx, r.db, scope, false) }
	work, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var asset *DraftAsset
	if task.State == "completed" {
		if !imageResultURL(task.ResultURL) {
			return InputError("图片结果地址不可用")
		}
		download := j.DownloadToAPIs
		if download == nil {
			download = oaedit.NewToAPIsImageClient("", "", nil).Download
		}
		data, err := download(work, task.ResultURL)
		if err != nil {
			return err
		}
		object, err := j.Content.uploadDraftObject(work, scope, "generated-image", data)
		if err != nil {
			return err
		}
		asset = &object
	} else {
		job.Failure = "图片生成未完成，请重试"
	}
	job.settlement = toAPIsSettlement(task, asset != nil)
	job.settlement.WorkspaceID, job.settlement.EntryID = tenantID, job.creditID
	if err := r.commitToAPIsResult(ctx, scope, &job, attemptID, version, asset); err != nil {
		return err
	}
	job.State = imageSettling
	_, err = j.recover(ctx, scope, job)
	return err
}

type imageOwnerReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkImageOwner(ctx context.Context, q imageOwnerReader, scope Scope, lock bool) error {
	query := `SELECT tenant_id FROM authorizer WHERE appid=?`
	if lock {
		query += ` FOR SHARE`
	}
	var owner sql.NullInt64
	err := q.QueryRowContext(ctx, query, scope.AppID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!owner.Valid || owner.Int64 != scope.TenantID) {
		return ErrNotFound
	}
	return err
}

func (r *Repository) claimToAPIsResult(ctx context.Context, attemptID int64, task *oaedit.ToAPIsImageTask) (int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // Closed by commit on success.
	var id, status, upstream, state string
	var version int64
	var busy bool
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(t.task_id,''),a.status,t.toapis_status,j.state,a.lease_version,
		COALESCE(a.lease_until > NOW(3),0) FROM official_image_job_attempt a
		JOIN official_image_job_toapis t ON t.attempt_id=a.id
		JOIN official_image_job j ON j.id=a.image_job_id WHERE a.id=? AND a.platform='toapis' FOR UPDATE`, attemptID).
		Scan(&id, &status, &upstream, &state, &version, &busy)
	if errors.Is(err, sql.ErrNoRows) || err == nil && id != task.ID {
		return 0, ErrNotFound
	}
	if err != nil || busy || state != imageRunning || status != "submitted" && status != "compensation_pending" {
		return 0, err
	}
	if status == "compensation_pending" {
		if upstream != task.State {
			return 0, ErrRevision
		}
		// Retries take the saved receipt, not a conflicting or less complete replay.
		err := tx.QueryRowContext(ctx, `SELECT result_url,billing_status,billing_credits,billing_cost_usd,usage_json,
			COALESCE(FLOOR(UNIX_TIMESTAMP(toapis_finished_at)),0),COALESCE(FLOOR(UNIX_TIMESTAMP(toapis_completed_at)),0)
			FROM official_image_job_toapis WHERE attempt_id=?`, attemptID).
			Scan(&task.ResultURL, &task.BillingStatus, &task.Credits, &task.CostUSD, &task.Usage, &task.FinishedAt, &task.CompletedAt)
		if err != nil {
			return 0, err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE official_image_job_toapis SET toapis_status=?,result_url=?,billing_status=?,
		billing_credits=?,billing_cost_usd=?,usage_json=?,error_code=?,toapis_finished_at=FROM_UNIXTIME(NULLIF(?,0)),
		toapis_completed_at=FROM_UNIXTIME(NULLIF(?,0)),toapis_expires_at=FROM_UNIXTIME(NULLIF(?,0)),updated_at=NOW(3)
		WHERE attempt_id=?`, task.State, task.ResultURL, task.BillingStatus, task.Credits, task.CostUSD, []byte(task.Usage),
		task.ErrorCode, task.FinishedAt, task.CompletedAt, task.ExpiresAt, attemptID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE official_image_job_attempt SET status='compensation_pending',
		lease_version=lease_version+1,lease_until=DATE_ADD(NOW(3), INTERVAL 60 SECOND),updated_at=NOW(3) WHERE id=?`, attemptID); err != nil {
		return 0, err
	}
	return version + 1, tx.Commit()
}

func (r *Repository) commitToAPIsResult(ctx context.Context, scope Scope, job *ImageJob, attemptID, version int64, asset *DraftAsset) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // Closed by commit on success.
	if asset != nil {
		if err := checkImageOwner(ctx, tx, scope, true); err != nil {
			return err
		}
	}
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(lease_until>NOW(3),0) FROM official_image_job_attempt
		WHERE id=? AND active_job_id=? AND status='compensation_pending' AND lease_version=? FOR UPDATE`, attemptID, job.ID, version).Scan(&held); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrRevision
		}
		return err
	}
	if !held {
		return ErrRevision
	}
	state := "failed"
	if asset != nil {
		if err := r.insertDraftAssetWith(ctx, tx, scope, asset); err != nil {
			return err
		}
		job.AssetID, state = asset.ID, "completed"
	}
	if err := recordImageResultWith(ctx, tx, scope, *job); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE official_image_job_attempt SET status=?,finished_at=NOW(3),lease_until=NULL
		WHERE id=?`, state, attemptID); err != nil {
		return err
	}
	if asset != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE official_image_job_toapis SET download_status='delivered' WHERE attempt_id=?`, attemptID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func toAPIsSettlement(task oaedit.ToAPIsImageTask, delivered bool) aicredit.ImageFinish {
	finish := aicredit.ImageFinish{Disposition: aicredit.ImageReview, RequestID: task.ID}
	if task.FinishedAt > 0 {
		finish.FinishedAt = time.Unix(task.FinishedAt, 0).UTC()
	} else if task.CompletedAt > 0 {
		finish.FinishedAt = time.Unix(task.CompletedAt, 0).UTC()
	}
	if task.BillingStatus == "refunded" {
		finish.Disposition = aicredit.ImageRelease
		return finish
	}
	if !delivered || task.State != "completed" || task.BillingStatus != "settled" {
		return finish
	}
	var usage struct {
		Type     string `json:"charge_type"`
		Requests int    `json:"requests"`
		Results  int    `json:"results"`
	}
	if json.Unmarshal(task.Usage, &usage) == nil && (usage.Type == "per_request" && usage.Requests == 1 || usage.Type == "per_image" && usage.Results == 1) {
		finish.Disposition = aicredit.ImageCharge
		finish.Usage = &oaedit.ImageUsage{OutputImages: 1}
	}
	return finish
}
