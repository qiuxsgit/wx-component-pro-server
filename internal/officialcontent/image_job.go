package officialcontent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type ImageBilling interface {
	QuoteImage(context.Context, int64, oaedit.ImageSpec) (aicredit.ImageQuote, error)
	BeginImage(context.Context, aicredit.ImageBegin) (aicredit.Entry, error)
	FinishImage(context.Context, aicredit.ImageFinish) error
	ImageCreditEntry(context.Context, int64, int64) (aicredit.Entry, error)
}

// ImageJobs retains a small record before making a potentially billable upstream call.
type ImageJobs struct {
	Content        *Service
	Credits        ImageBilling
	Usage          *aicredit.Service
	Access         oaedit.AccessWriter
	Model          func(context.Context) (oaedit.SelectedImageModel, error)
	SubmitToAPIs   ToAPIsImageSubmitter
	DownloadToAPIs ToAPIsImageDownloader
	QueryToAPIs    ToAPIsImageQuerier
	ToAPIsCallback func(context.Context, bool) (string, error)
}

type ImageJobInput struct {
	DraftID   int64  `json:"draft_id,string"`
	ArticleID string `json:"article_id"`
	Purpose   string `json:"purpose"`
	Prompt    string `json:"prompt"`
	RequestID string `json:"request_id"`
	Points    *int64 `json:"points,string"`
}

type ImageQuote struct {
	aicredit.ImageQuote
	ModelName string `json:"model_name"`
}

type ImageJob struct {
	ID             int64  `json:"id,string"`
	DraftID        int64  `json:"draft_id,string"`
	ArticleID      string `json:"article_id"`
	Purpose        string `json:"purpose"`
	State          string `json:"state"`
	AssetID        int64  `json:"asset_id,string,omitempty"`
	FrozenPoints   int64  `json:"frozen_points,string"`
	ChargedPoints  int64  `json:"charged_points,string"`
	BillingPending bool   `json:"billing_pending,omitempty"`
	Failure        string `json:"error,omitempty"`

	fingerprint string
	creditID    int64
	deadline    time.Time
	settlement  aicredit.ImageFinish
	prompt      string
}

const (
	imageRunning         = "running"
	imageSettling        = "settling"
	imageSucceeded       = "succeeded"
	imageFailed          = "failed"
	imageJobWriteTimeout = 8 * time.Second
)

var imageRequestID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func (j ImageJobs) prepare(ctx context.Context, scope Scope, in *ImageJobInput) (oaedit.SelectedImageModel, error) {
	if in.DraftID <= 0 || in.ArticleID == "" || in.Purpose != "cover" && in.Purpose != "body" {
		return oaedit.SelectedImageModel{}, InputError("请选择已保存的文章与生图用途")
	}
	if in.Prompt == "" || len(in.Prompt) > 2400 {
		return oaedit.SelectedImageModel{}, InputError("请输入不超过 2400 字节的图片描述")
	}
	draft, err := j.Content.GetPlatformDraft(ctx, scope, in.DraftID)
	if err != nil {
		return oaedit.SelectedImageModel{}, err
	}
	if draft.Locked || platformPublishing(draft.WechatState) {
		return oaedit.SelectedImageModel{}, ErrDraftBusy
	}
	if !slices.ContainsFunc(draft.Articles, func(article PlatformArticle) bool { return article.ID == in.ArticleID }) {
		return oaedit.SelectedImageModel{}, ErrNotFound
	}
	if _, err := j.Content.draftAssetStore(ctx); err != nil {
		return oaedit.SelectedImageModel{}, err
	}
	if j.Model == nil || j.Credits == nil {
		return oaedit.SelectedImageModel{}, aicredit.ErrUnavailable
	}
	model, err := j.Model(ctx)
	if err != nil {
		return model, err
	}
	fragments, err := oaedit.ReadFragments(ctx, j.Content.Jobs.db, "image")
	if err != nil {
		return model, err
	}
	prefix := fragments["image_"+in.Purpose]
	if strings.TrimSpace(prefix) == "" {
		return model, InputError("生图配置缺失，请联系管理员补齐配置")
	}
	in.Prompt = prefix + "\n\n" + in.Prompt
	if model.Meter == oaedit.ImageToken && int64(len(in.Prompt)) > model.InputTokens {
		return model, InputError("图片描述超出当前模型的计费输入限制，请缩短后重试")
	}
	return model, nil
}

func (j ImageJobs) Quote(ctx context.Context, scope Scope, in ImageJobInput) (ImageQuote, error) {
	in.Prompt = strings.TrimSpace(in.Prompt)
	model, err := j.prepare(ctx, scope, &in)
	if err != nil {
		return ImageQuote{}, err
	}
	quote, err := j.Credits.QuoteImage(ctx, model.ID, model.Spec)
	return ImageQuote{ImageQuote: quote, ModelName: model.Name}, err
}

func (j ImageJobs) Start(ctx context.Context, scope Scope, actorID int64, in ImageJobInput) (ImageJob, error) {
	if !imageRequestID.MatchString(in.RequestID) || in.Points == nil || *in.Points < 0 {
		return ImageJob{}, InputError("请重新确认图片生成报价")
	}
	in.Prompt = strings.TrimSpace(in.Prompt)
	key := revision([]string{"official-image", strconv.FormatInt(actorID, 10), in.RequestID})
	fingerprint := revision([]string{scope.AppID, strconv.FormatInt(in.DraftID, 10), in.ArticleID, in.Purpose, in.Prompt})
	existing, err := j.Content.Jobs.imageJobByKey(ctx, scope, actorID, in.RequestID)
	if err == nil {
		if existing.fingerprint != fingerprint {
			return ImageJob{}, aicredit.ErrDuplicate
		}
		return j.recover(ctx, scope, existing)
	}
	if !errors.Is(err, ErrNotFound) {
		return ImageJob{}, err
	}
	model, err := j.prepare(ctx, scope, &in)
	if err != nil {
		return ImageJob{}, err
	}
	if model.Platform == "toapis" {
		return j.startToAPIs(ctx, scope, actorID, in, model, fingerprint)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageJobWriteTimeout)
	defer cancel()
	if err := scope.Recheck(ctx); err != nil {
		return ImageJob{}, err
	}
	deadline := time.Now().Add(oaedit.TotalTimeout).UTC()
	operation := "generate_image"
	if in.Purpose == "cover" {
		operation = "generate_cover"
	}
	entry, err := j.Credits.BeginImage(ctx, aicredit.ImageBegin{
		BeginInput: aicredit.BeginInput{
			WorkspaceID: scope.TenantID, ActorID: actorID, AppID: scope.AppID, RequestKey: key,
			Fingerprint: fingerprint, ModelID: model.ID, ModelName: model.Name,
			Markup: model.Markup, Deadline: deadline, Operation: operation,
		},
		Spec: model.Spec, ConfirmedPoints: *in.Points,
	})
	if err != nil && !errors.Is(err, aicredit.ErrAlreadyStarted) {
		return ImageJob{}, err
	}
	if entry.ID != 0 {
		deadline = time.Unix(entry.DeadlineAt, 0).UTC()
		if entry.ModelID != 0 && entry.ModelID != model.ID ||
			len(entry.Stages) > 0 && entry.Stages[0].ImageSpec != nil && *entry.Stages[0].ImageSpec != model.Spec {
			return ImageJob{}, aicredit.ErrQuoteChanged
		}
	}
	job := ImageJob{
		DraftID: in.DraftID, ArticleID: in.ArticleID, Purpose: in.Purpose, State: imageRunning,
		creditID: entry.ID, FrozenPoints: entry.Held, fingerprint: fingerprint, deadline: deadline,
	}
	if entry.ID != 0 && entry.State != aicredit.Running {
		job.State, job.Failure = imageFailed, "原图片任务已结束，请重新生成"
	}
	if err := j.Content.Jobs.insertImageJob(ctx, scope, actorID, in.RequestID, &job); err != nil {
		if !database.IsDuplicateKey(err, "uk_official_image_job_request") {
			return ImageJob{}, err
		}
		existing, err := j.Content.Jobs.imageJobByKey(ctx, scope, actorID, in.RequestID)
		if err != nil || existing.fingerprint != fingerprint {
			return ImageJob{}, aicredit.ErrDuplicate
		}
		return j.recover(ctx, scope, existing)
	}
	if job.State == imageRunning {
		go j.generate(scope, job, model, in.Prompt, actorID, operation, entry)
	}
	return job, nil
}

func (j ImageJobs) generate(scope Scope, job ImageJob, model oaedit.SelectedImageModel, prompt string, actorID int64, operation string, entry aicredit.Entry) {
	ctx, cancel := context.WithDeadline(context.Background(), job.deadline)
	defer cancel()
	var result oaedit.GeneratedImage
	var finished time.Time
	var usageRun *aicredit.ImageUsageRun
	failure := "图片生成失败，请重试"
	if err := scope.Recheck(ctx); err == nil {
		if j.Usage != nil {
			usageRun, err = j.Usage.StartImageUsage(ctx, job.ID, scope.TenantID, actorID, scope.AppID, operation, job.deadline, model, entry)
		}
		if err == nil {
			accessCtx := j.imageAccess(ctx, scope, job.ID, actorID, operation, model)
			result, err = oaedit.GenerateImage(accessCtx, model, prompt)
			finished = time.Now().UTC()
			if usageRun != nil {
				store, stop := context.WithTimeout(context.WithoutCancel(ctx), imageJobWriteTimeout)
				if usageErr := usageRun.Finish(store, result, finished); usageErr != nil {
					slog.ErrorContext(store, "公众号图片用量记录更新失败", "image_job_id", job.ID, "err", usageErr)
				}
				stop()
			}
			if err == nil {
				asset, err := j.Content.UploadDraftAsset(ctx, scope, "generated-image", result.Bytes)
				if err == nil {
					job.AssetID, failure = asset.ID, ""
				} else {
					failure = "图片已生成，保存失败，请重试"
				}
			}
		} else {
			slog.ErrorContext(ctx, "公众号图片用量记录创建失败", "image_job_id", job.ID, "err", err)
		}
	}
	store, stop := context.WithTimeout(context.WithoutCancel(ctx), imageJobWriteTimeout)
	defer stop()
	if job.AssetID == 0 {
		result.Usage = nil
	}
	job.Failure = failure
	job.settlement = aicredit.ImageFinish{
		WorkspaceID: scope.TenantID, EntryID: job.creditID, Usage: result.Usage,
		RequestID: result.RequestID, ServiceTier: result.ServiceTier, FinishedAt: finished,
	}
	err := j.Content.Jobs.recordImageResult(store, scope, job)
	if err == nil {
		job.State = imageSettling
		_, err = j.recover(store, scope, job)
	}
	if err != nil && !errors.Is(err, ErrRevision) {
		slog.ErrorContext(store, "公众号图片任务结果写入失败", "image_job_id", job.ID, "err", err)
	}
}

func (j ImageJobs) Get(ctx context.Context, scope Scope, id int64) (ImageJob, error) {
	job, err := j.Content.Jobs.imageJob(ctx, scope, id)
	if err != nil {
		return job, err
	}
	return j.recover(ctx, scope, job)
}

func (j ImageJobs) List(ctx context.Context, scope Scope, draftID int64, articleID string) ([]ImageJob, error) {
	if draftID <= 0 || articleID == "" {
		return nil, InputError("请选择已保存的文章")
	}
	items, err := j.Content.Jobs.listImageJobs(ctx, scope, draftID, articleID)
	if err != nil {
		return nil, err
	}
	for i, job := range items {
		items[i], err = j.recover(ctx, scope, job)
		if err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (j ImageJobs) recover(ctx context.Context, scope Scope, job ImageJob) (ImageJob, error) {
	if job.State == imageRunning && !time.Now().Before(job.deadline) {
		var async bool
		if err := j.Content.Jobs.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM official_image_job_attempt WHERE active_job_id=?)`, job.ID).Scan(&async); err != nil {
			return job, err
		}
		if async {
			return job, nil // The synchronous timeout must not release an async reservation.
		}
		job.Failure = "图片生成超时，请重试"
		job.settlement = aicredit.ImageFinish{WorkspaceID: scope.TenantID, EntryID: job.creditID, FinishedAt: time.Now().UTC()}
		if err := j.Content.Jobs.recordImageResult(ctx, scope, job); err != nil {
			if errors.Is(err, ErrRevision) {
				return j.Get(ctx, scope, job.ID)
			}
			return job, err
		}
		job.State = imageSettling
	}
	settling := job.State == imageSettling
	if !settling && !job.BillingPending {
		return job, nil
	}
	if settling && job.creditID != 0 {
		if err := j.Credits.FinishImage(ctx, job.settlement); err != nil {
			return job, err
		}
	}
	if job.creditID != 0 {
		entry, err := j.Credits.ImageCreditEntry(ctx, scope.TenantID, job.creditID)
		if err != nil {
			return job, err
		}
		job.ChargedPoints, job.BillingPending = entry.Points, entry.State == aicredit.Pending
	}
	persistedState := job.State
	job.State, job.FrozenPoints = imageFailed, 0
	if job.AssetID != 0 {
		job.State = imageSucceeded
	}
	if !settling && job.BillingPending {
		return job, nil
	}
	err := j.Content.Jobs.finalizeImageJob(ctx, scope, job, persistedState)
	return job, err
}

const imageJobColumns = "id,draft_id,article_id,purpose,state,asset_id,frozen_points,charged_points,billing_pending,failure,fingerprint,credit_id,deadline_at,settlement"

func scanImageJob(row jobScanner) (ImageJob, error) {
	var job ImageJob
	var raw []byte
	err := row.Scan(&job.ID, &job.DraftID, &job.ArticleID, &job.Purpose, &job.State, &job.AssetID, &job.FrozenPoints,
		&job.ChargedPoints, &job.BillingPending, &job.Failure, &job.fingerprint, &job.creditID, &job.deadline, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return job, ErrNotFound
	}
	if err == nil && len(raw) > 0 {
		err = json.Unmarshal(raw, &job.settlement)
	}
	return job, err
}

func (r *Repository) imageJob(ctx context.Context, scope Scope, id int64) (ImageJob, error) {
	return scanImageJob(r.db.QueryRowContext(ctx, "SELECT "+imageJobColumns+" FROM official_image_job WHERE tenant_id=? AND appid=? AND id=?",
		scope.TenantID, scope.AppID, id))
}

func (r *Repository) imageJobByKey(ctx context.Context, scope Scope, actorID int64, key string) (ImageJob, error) {
	return scanImageJob(r.db.QueryRowContext(ctx, "SELECT "+imageJobColumns+
		" FROM official_image_job WHERE tenant_id=? AND appid=? AND actor_id=? AND request_key=?", scope.TenantID, scope.AppID, actorID, key))
}

func (r *Repository) listImageJobs(ctx context.Context, scope Scope, draftID int64, articleID string) ([]ImageJob, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+imageJobColumns+" FROM official_image_job"+
		" WHERE tenant_id=? AND appid=? AND draft_id=? AND article_id=? ORDER BY created_at DESC,id DESC LIMIT 20",
		scope.TenantID, scope.AppID, draftID, articleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	items := make([]ImageJob, 0)
	for rows.Next() {
		job, err := scanImageJob(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, job)
	}
	return items, rows.Err()
}

func (r *Repository) insertImageJob(ctx context.Context, scope Scope, actorID int64, key string, job *ImageJob) error {
	return r.ids.Insert(ctx, "official_image_job", func(id int64) error {
		job.ID = id
		_, err := r.db.ExecContext(ctx, `INSERT INTO official_image_job
			(id,tenant_id,appid,actor_id,draft_id,article_id,purpose,request_key,fingerprint,state,credit_id,frozen_points,failure,deadline_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, scope.TenantID, scope.AppID, actorID, job.DraftID, job.ArticleID, job.Purpose,
			key, job.fingerprint, job.State, job.creditID, job.FrozenPoints, job.Failure, job.deadline)
		return err
	})
}

func (r *Repository) recordImageResult(ctx context.Context, scope Scope, job ImageJob) error {
	return recordImageResultWith(ctx, r.db, scope, job)
}

func recordImageResultWith(ctx context.Context, writer draftAssetWriter, scope Scope, job ImageJob) error {
	raw, err := json.Marshal(job.settlement)
	if err != nil {
		return err
	}
	result, err := writer.ExecContext(ctx, `UPDATE official_image_job SET state=?,asset_id=?,failure=?,settlement=?
		WHERE tenant_id=? AND appid=? AND id=? AND state=?`, imageSettling, job.AssetID, job.Failure, raw,
		scope.TenantID, scope.AppID, job.ID, imageRunning)
	if err != nil {
		return err
	}
	// A matching row always changes its state from running to settling.
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrRevision
	}
	return err
}

func (r *Repository) finalizeImageJob(ctx context.Context, scope Scope, job ImageJob, previous string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE official_image_job SET state=?,charged_points=?,frozen_points=0,billing_pending=?,settlement=NULL
		WHERE tenant_id=? AND appid=? AND id=? AND state=?`, job.State, job.ChargedPoints, job.BillingPending, scope.TenantID, scope.AppID, job.ID, previous)
	return err
}

func (j ImageJobs) imageAccess(ctx context.Context, scope Scope, jobID, actorID int64, operation string, model oaedit.SelectedImageModel) context.Context {
	return oaedit.WithModelAccess(ctx, oaedit.ModelAccess{WorkspaceID: scope.TenantID, UserID: actorID, AppID: scope.AppID,
		RunKey: "image-" + strconv.FormatInt(jobID, 10), Round: 1, Operation: operation, ProviderName: model.ProviderName, Model: model.Model}, j.Access)
}
