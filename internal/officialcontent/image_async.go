package officialcontent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type ToAPIsImageSubmitter func(context.Context, oaedit.SelectedImageModel, oaedit.ToAPIsImageRequest) (oaedit.ToAPIsImageTask, error)
type ToAPIsImageDownloader func(context.Context, string) ([]byte, error)

// ToAPIsImageSubmitter and ToAPIsImageDownloader are injectable seams for the async provider.
func (j ImageJobs) startToAPIs(ctx context.Context, scope Scope, actorID int64, in ImageJobInput, model oaedit.SelectedImageModel, fingerprint string) (ImageJob, error) {
	if model.Meter != oaedit.ImageCount {
		return ImageJob{}, oaedit.ErrPriceUnavailable
	}
	if err := scope.Recheck(ctx); err != nil {
		return ImageJob{}, err
	}
	key := revision([]string{"official-image", strconv.FormatInt(actorID, 10), in.RequestID})
	deadline := time.Now().Add(oaedit.TotalTimeout).UTC()
	operation := "generate_image"
	if in.Purpose == "cover" {
		operation = "generate_cover"
	}
	var err error
	callbackURL := ""
	if j.ToAPIsCallback != nil {
		callbackURL, err = j.ToAPIsCallback(ctx, model.WebhookConfigured)
		if err != nil {
			return ImageJob{}, err
		}
	}
	begin := aicredit.ImageBegin{BeginInput: aicredit.BeginInput{
		WorkspaceID: scope.TenantID, ActorID: actorID, AppID: scope.AppID, RequestKey: key,
		Fingerprint: fingerprint, ModelID: model.ID, ModelName: model.Name, Markup: model.Markup,
		Deadline: deadline, Operation: operation,
	}, Spec: model.Spec, ConfirmedPoints: *in.Points}
	credits, ok := j.Credits.(interface {
		BeginImageWith(context.Context, aicredit.ImageBegin, func(*sql.Tx, aicredit.Entry) error) (aicredit.Entry, error)
	})
	if !ok {
		return ImageJob{}, aicredit.ErrUnavailable
	}
	var job ImageJob
	_, err = credits.BeginImageWith(ctx, begin, func(tx *sql.Tx, entry aicredit.Entry) error {
		job = ImageJob{DraftID: in.DraftID, ArticleID: in.ArticleID, Purpose: in.Purpose, State: imageRunning,
			creditID: entry.ID, FrozenPoints: entry.Held, fingerprint: fingerprint, deadline: deadline, prompt: in.Prompt}
		return j.Content.Jobs.insertAsyncImage(ctx, tx, scope, actorID, in.RequestID, &job,
			asyncImageRequest{Prompt: in.Prompt, Spec: model.Spec}, asyncImageAttempt{
				ProviderID: model.ProviderID, ProviderName: model.ProviderName, Platform: model.Platform,
				Model: model.Model, ModelName: model.Name, BaseURL: model.BaseURL, Key: model.Key,
			}, asyncToAPIs{CallbackURL: callbackURL}, entry)
	})
	if err != nil {
		if errors.Is(err, aicredit.ErrAlreadyStarted) || database.IsDuplicateKey(err, "uk_official_image_job_request") {
			existing, lookupErr := j.Content.Jobs.imageJobByKey(ctx, scope, actorID, in.RequestID)
			if lookupErr != nil {
				return ImageJob{}, lookupErr
			}
			if existing.fingerprint != fingerprint {
				return ImageJob{}, aicredit.ErrDuplicate
			}
			return j.recover(ctx, scope, existing)
		}
		return ImageJob{}, err
	}
	go j.submitToAPIs(scope, job, model, callbackURL, actorID, operation)
	return job, nil
}

func (j ImageJobs) submitToAPIs(scope Scope, job ImageJob, model oaedit.SelectedImageModel, callback string, actorID int64, operation string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	submit := j.SubmitToAPIs
	if submit == nil {
		client := oaedit.NewToAPIsImageClient(model.BaseURL, model.Key, model.HTTPClient)
		submit = func(ctx context.Context, _ oaedit.SelectedImageModel, input oaedit.ToAPIsImageRequest) (oaedit.ToAPIsImageTask, error) {
			return client.Submit(ctx, input)
		}
	}
	accessCtx := j.imageAccess(ctx, scope, job.ID, actorID, operation, model)
	task, err := submit(accessCtx, model, oaedit.ToAPIsImageRequest{Model: model.Model, Prompt: job.prompt, N: 1, CallbackURL: callback})
	writeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), imageJobWriteTimeout)
	defer stop()
	if err != nil {
		status := "unknown"
		if errors.Is(err, oaedit.ErrToAPIsSubmissionRejected) {
			status = "failed"
		}
		if recordErr := j.Content.Jobs.markAsyncSubmissionFailure(writeCtx, scope, job, status, safeImageError(err)); recordErr != nil {
			slog.ErrorContext(writeCtx, "记录生图提交失败状态失败", "job_id", job.ID)
		} else if _, settleErr := j.Get(writeCtx, scope, job.ID); settleErr != nil {
			slog.ErrorContext(writeCtx, "结算生图提交失败任务失败", "job_id", job.ID)
		}
		return
	}
	if err := j.Content.Jobs.updateAsyncSubmission(writeCtx, job.ID, task); err != nil {
		if recordErr := j.Content.Jobs.markAsyncSubmissionFailure(writeCtx, scope, job, "unknown", "提交结果写回失败，请核对上游任务"); recordErr != nil {
			slog.ErrorContext(writeCtx, "记录生图提交结果失败", "job_id", job.ID)
		}
	}
}

func safeImageError(err error) string {
	if errors.Is(err, oaedit.ErrToAPIsSubmissionRejected) {
		return "上游拒绝了图片生成请求"
	}
	if errors.Is(err, oaedit.ErrToAPIsSubmissionUnknown) {
		return "图片生成提交结果待核对"
	}
	return "图片生成提交失败，请重试"
}

func (r *Repository) markAsyncSubmissionFailure(ctx context.Context, scope Scope, job ImageJob, status, message string) error {
	disposition := aicredit.ImageReview
	if status == "failed" {
		disposition = aicredit.ImageRelease
	}
	payload, err := json.Marshal(aicredit.ImageFinish{WorkspaceID: scope.TenantID, EntryID: job.creditID, Disposition: disposition})
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `UPDATE official_image_job_attempt a
		JOIN official_image_job_toapis t ON t.attempt_id=a.id
		JOIN official_image_job j ON j.id=a.image_job_id
		SET a.status=?,a.failure_message=?,j.state='settling',j.failure=?,j.settlement=?
		WHERE j.id=? AND j.tenant_id=? AND j.appid=? AND j.state='running' AND a.status='pending' AND t.task_id IS NULL`,
		status, message, message, payload, job.ID, scope.TenantID, scope.AppID)
	return err
}

func imageResultURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == ""
}
