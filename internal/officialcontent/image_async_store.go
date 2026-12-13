package officialcontent

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type asyncImageRequest struct {
	Prompt string
	Spec   oaedit.ImageSpec
	RunKey string
	Anchor string
}

type asyncImageAttempt struct {
	ProviderID   int64
	ProviderName string
	Platform     string
	Model        string
	ModelName    string
	BaseURL      string
	Key          string
}

type asyncToAPIs struct {
	CallbackURL string
}

func (r *Repository) insertAsyncImage(ctx context.Context, tx *sql.Tx, scope Scope, actorID int64, key string, job *ImageJob, request asyncImageRequest, attempt asyncImageAttempt, toapis asyncToAPIs, entry aicredit.Entry) error {
	if err := r.insertImageJobTx(ctx, tx, scope, actorID, key, job); err != nil {
		return err
	}
	requestID, err := r.ids.Next(ctx, "official_image_job_request")
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO official_image_job_request
		(id,image_job_id,prompt,width,height,quality,run_key,anchor) VALUES (?,?,?,?,?,?,?,?)`,
		requestID, job.ID, request.Prompt, request.Spec.Width, request.Spec.Height, request.Spec.Quality, request.RunKey, request.Anchor); err != nil {
		return err
	}
	attemptID, err := r.ids.Next(ctx, "official_image_job_attempt")
	if err != nil {
		return err
	}
	keyHash := sha256.Sum256([]byte(attempt.Key))
	if _, err := tx.ExecContext(ctx, `INSERT INTO official_image_job_attempt
		(id,image_job_id,provider_id,provider_name,platform,model,model_name,base_url,api_key_sha256,status,active_job_id,next_poll_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, attemptID, job.ID, attempt.ProviderID, attempt.ProviderName, attempt.Platform,
		attempt.Model, attempt.ModelName, attempt.BaseURL, keyHash[:], "pending", job.ID, time.Now().UTC()); err != nil {
		return err
	}
	toapisID, err := r.ids.Next(ctx, "official_image_job_toapis")
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO official_image_job_toapis
		(id,attempt_id,callback_url,toapis_status,download_status) VALUES (?,?,?,?,?)`,
		toapisID, attemptID, toapis.CallbackURL, "pending", "")
	return err
}

func (r *Repository) insertImageJobTx(ctx context.Context, tx *sql.Tx, scope Scope, actorID int64, key string, job *ImageJob) error {
	return r.ids.Insert(ctx, "official_image_job", func(id int64) error {
		job.ID = id
		_, err := tx.ExecContext(ctx, `INSERT INTO official_image_job
			(id,tenant_id,appid,actor_id,draft_id,article_id,purpose,request_key,fingerprint,state,credit_id,frozen_points,failure,deadline_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, scope.TenantID, scope.AppID, actorID, job.DraftID, job.ArticleID, job.Purpose,
			key, job.fingerprint, job.State, job.creditID, job.FrozenPoints, job.Failure, job.deadline)
		return err
	})
}

func (r *Repository) updateAsyncSubmission(ctx context.Context, jobID int64, task oaedit.ToAPIsImageTask) error {
	result, err := r.db.ExecContext(ctx, `UPDATE official_image_job_attempt a
		JOIN official_image_job_toapis t ON t.attempt_id=a.id
		SET a.status=?,a.submitted_at=NOW(3),a.next_poll_at=DATE_ADD(NOW(3),INTERVAL 60 SECOND),
			t.task_id=?,t.toapis_status=?,t.toapis_created_at=FROM_UNIXTIME(NULLIF(?,0))
		WHERE a.image_job_id=? AND a.status='pending' AND t.task_id IS NULL`,
		"submitted", task.ID, task.State, task.CreatedAt, jobID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 2 { // Both joined rows change: status and task ID.
		return fmt.Errorf("officialcontent: async submission state changed")
	}
	return nil
}

func (r *Repository) claimAsyncDelivery(ctx context.Context, attemptID int64) (bool, error) {
	result, err := r.db.ExecContext(ctx, `UPDATE official_image_job_toapis
		SET download_status='downloading',updated_at=NOW(3)
		WHERE attempt_id=? AND toapis_status='completed' AND download_status IN ('','retry')`, attemptID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return count == 1, nil
}

func (r *Repository) markAsyncDownload(ctx context.Context, attemptID int64, status string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE official_image_job_toapis SET download_status=?,updated_at=NOW(3)
		WHERE attempt_id=? AND download_status='downloading'`, status, attemptID)
	return err
}

func (r *Repository) markAsyncDelivered(ctx context.Context, attemptID, assetID int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE official_image_job_toapis t
		JOIN official_image_job_attempt a ON a.id=t.attempt_id
		JOIN official_image_job j ON j.id=a.image_job_id
		SET t.download_status='delivered', j.asset_id=?, j.state='settling', j.frozen_points=j.frozen_points
		WHERE t.attempt_id=? AND t.download_status='downloading' AND j.asset_id=0`, assetID, attemptID)
	return err
}

func (r *Repository) asyncByAttempt(ctx context.Context, attemptID int64) (ImageJob, int64, string, error) {
	var job ImageJob
	var tenantID int64
	var appID string
	var raw []byte
	err := r.db.QueryRowContext(ctx, `SELECT j.id,j.draft_id,j.article_id,j.purpose,j.state,j.asset_id,j.frozen_points,j.charged_points,
		j.billing_pending,j.failure,j.fingerprint,j.credit_id,j.deadline_at,j.settlement,j.tenant_id,j.appid
		FROM official_image_job j JOIN official_image_job_attempt a ON a.image_job_id=j.id WHERE a.id=?`, attemptID).
		Scan(&job.ID, &job.DraftID, &job.ArticleID, &job.Purpose, &job.State, &job.AssetID, &job.FrozenPoints, &job.ChargedPoints,
			&job.BillingPending, &job.Failure, &job.fingerprint, &job.creditID, &job.deadline, &raw, &tenantID, &appID)
	if err == sql.ErrNoRows {
		return ImageJob{}, 0, "", ErrNotFound
	}
	if err != nil {
		return ImageJob{}, 0, "", err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &job.settlement); err != nil {
			return ImageJob{}, 0, "", err
		}
	}
	return job, tenantID, appID, nil
}
