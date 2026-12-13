package officialcontent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

// ToAPIsWebhookProvider locates the callback's owner; unknown tasks are matched after submission.
func (j ImageJobs) ToAPIsWebhookProvider(ctx context.Context, taskID string) (provider int64, disabled bool, err error) {
	if taskID == "" {
		return 0, false, nil
	}
	err = j.Content.Jobs.db.QueryRowContext(ctx, `SELECT a.provider_id,t.callback_url=''
  FROM official_image_job_toapis t JOIN official_image_job_attempt a ON a.id=t.attempt_id WHERE t.task_id=? AND a.platform='toapis'`, taskID).Scan(&provider, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return provider, disabled, err
}

// ReceiveToAPIsWebhook returns success only after the verified receipt is durable.
func (j ImageJobs) ReceiveToAPIsWebhook(ctx context.Context, provider int64, eventID string, task oaedit.ToAPIsImageTask) error {
	if provider == 0 {
		return ErrNotFound
	}
	r := j.Content.Jobs
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	err = r.ids.Insert(ctx, "official_image_job_webhook_event", func(id int64) error {
		_, err := r.db.ExecContext(ctx, `INSERT INTO official_image_job_webhook_event(id,platform,provider_id,event_id,task_id,payload)
   VALUES(?,'toapis',?,?,?,?)`, id, provider, eventID, task.ID, payload)
		return err
	})
	if database.IsDuplicateKey(err, "uk_official_image_webhook_event") {
		return nil
	}
	return err
}

func (r *Repository) toAPIsReceipt(ctx context.Context, attemptID int64) (oaedit.ToAPIsImageTask, error) {
	var task oaedit.ToAPIsImageTask
	var raw []byte
	err := r.db.QueryRowContext(ctx, `SELECT e.payload FROM official_image_job_webhook_event e
  JOIN official_image_job_toapis t ON t.task_id=e.task_id AND t.callback_url<>''
  JOIN official_image_job_attempt a ON a.id=t.attempt_id AND a.provider_id=e.provider_id
  WHERE a.id=? AND e.platform='toapis' ORDER BY e.created_at,e.id LIMIT 1`, attemptID).Scan(&raw)
	if err != nil {
		return task, err
	}
	err = json.Unmarshal(raw, &task)
	return task, err
}
