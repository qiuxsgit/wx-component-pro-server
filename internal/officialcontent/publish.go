package officialcontent

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"slices"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type PublishJob struct {
	ID                   int64                    `json:"id,string"`
	MediaID              string                   `json:"media_id"`
	PlatformDraftID      int64                    `json:"platform_draft_id,string,omitempty"`
	PlatformRevision     string                   `json:"platform_revision,omitempty"`
	PublishID            string                   `json:"publish_id,omitempty"`
	MessageDataID        string                   `json:"msg_data_id,omitempty"`
	ArticleID            string                   `json:"article_id,omitempty"`
	Status               string                   `json:"status"`
	WechatStatus         *int                     `json:"wechat_status,omitempty"`
	SubmitCode           int                      `json:"submit_code,omitempty"`
	SubmitMessage        string                   `json:"submit_message,omitempty"`
	FailureReason        string                   `json:"failure_reason,omitempty"`
	Failed               []int                    `json:"fail_idx,omitempty"`
	Articles             []wxopen.OfficialArticle `json:"articles"`
	PublicationNotBefore *time.Time               `json:"publication_not_before,omitempty"`
	SubmittedAt          time.Time                `json:"submitted_at"`
	ResultConfirmedAt    *time.Time               `json:"result_confirmed_at,omitempty"`
	ResolvedAt           *time.Time               `json:"resolved_at,omitempty"`

	tenantID        int64
	appID, revision string
	version         int
}

var (
	ErrPublishResolve = errors.New("只有待核对的发布任务可以解除")
	ErrPublishRace    = errors.New("发布状态已有更新，请重试")
	ErrManagedDraft   = errors.New("请在关联的平台草稿处理这篇微信图文")
)

const publishLease = time.Minute

func (s *Service) SubmitPublish(ctx context.Context, scope Scope, id, version string) (PublishJob, error) {
	return s.submitPublish(ctx, scope, id, version, nil)
}

func (s *Service) submitPublish(ctx context.Context, scope Scope, id, version string, platform *PlatformDraft) (PublishJob, error) {
	if id == "" || version == "" {
		return PublishJob{}, InputError("缺少草稿标识或版本")
	}
	ctx, cancelBudget := context.WithTimeout(ctx, 37*time.Second)
	defer cancelBudget()
	unlock, err := s.lockDraft(ctx, scope.AppID, id)
	if errors.Is(err, ErrDraftBusy) {
		if active, findErr := s.Jobs.active(ctx, scope.AppID, id); findErr == nil && active.tenantID == scope.TenantID {
			return active, nil
		}
	}
	if err != nil {
		return PublishJob{}, err
	}
	defer unlock()
	if platform == nil {
		if err := s.rejectManagedWechatDraft(ctx, scope.AppID, id); err != nil {
			return PublishJob{}, err
		}
	}
	active, err := s.Jobs.active(ctx, scope.AppID, id)
	if err == nil {
		if active.tenantID != scope.TenantID {
			return PublishJob{}, ErrDraftBusy
		}
		return s.ageJob(ctx, active)
	}
	if !errors.Is(err, ErrNotFound) {
		return PublishJob{}, err
	}
	existing, err := s.Jobs.succeeded(ctx, scope, version)
	if err == nil && existing.MediaID == id {
		return existing, nil
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		return PublishJob{}, err
	}
	draft, err := s.GetDraft(ctx, scope.AppID, id)
	if err != nil {
		if platform != nil && isMissingWechatDraft(err) {
			return s.startMissingPlatformPublishReview(ctx, scope, *platform)
		}
		return PublishJob{}, err
	}
	if platform == nil && draft.Revision != version {
		return PublishJob{}, ErrRevision
	}
	if platform != nil && revision(wechatDraftFingerprints(draft.Articles)) != platform.wechatRevision {
		return PublishJob{}, ErrRevision
	}
	if platform == nil {
		if err := s.rejectUnlinkedPush(ctx, scope, draft); err != nil {
			return PublishJob{}, err
		}
	}
	token, err := s.token(ctx, scope.AppID, true)
	if err != nil {
		return PublishJob{}, err
	}
	if err := scope.Recheck(ctx); err != nil {
		return PublishJob{}, err
	}

	job := PublishJob{MediaID: id, Status: "submitting", Articles: draft.Articles, SubmittedAt: time.Now().UTC(),
		tenantID: scope.TenantID, appID: scope.AppID, revision: draft.Revision}
	if platform != nil {
		job.PlatformDraftID, job.PlatformRevision = platform.ID, platform.Revision
	}
	if err := s.Jobs.create(ctx, &job); err != nil {
		return PublishJob{}, err
	}

	submit, stop := context.WithTimeout(ctx, 20*time.Second)
	var scopeErr error
	ticket, submitErr := retryOfficial(submit, s, scope.AppID, true, token, func(current string) (wxopen.OfficialPublishTicket, error) {
		if scopeErr = scope.Recheck(submit); scopeErr != nil {
			return wxopen.OfficialPublishTicket{}, scopeErr
		}
		return s.Wx.SubmitOfficialPublish(submit, current, id)
	})
	stop()
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	var rejected *wxopen.APIError
	switch {
	case scopeErr != nil:
		job.Status = "failed"
		job.FailureReason = "提交前未能确认公众号归属"
		now := time.Now().UTC()
		job.ResultConfirmedAt = &now
	case errors.As(submitErr, &rejected):
		job.SubmitCode, job.SubmitMessage = rejected.ErrCode, rejected.ErrMsg
		job.Status = "failed"
		now := time.Now().UTC()
		job.ResultConfirmedAt = &now
	case submitErr != nil || ticket.PublishID == "":
		job.Status = "unknown"
		job.FailureReason = "微信未返回可核对的发布任务 ID，请先检查「微信已发布」"
	default:
		job.PublishID, job.MessageDataID = string(ticket.PublishID), string(ticket.MessageDataID)
		job.SubmitCode, job.SubmitMessage = ticket.Code, ticket.Message
		job.Status = "processing"
	}
	ok, err := s.Jobs.save(write, &job)
	if err != nil {
		return PublishJob{}, err
	}
	if !ok {
		return s.Jobs.get(write, scope, job.ID)
	}
	if job.Status == "processing" {
		probe, cancelProbe := context.WithTimeout(ctx, 3*time.Second)
		defer cancelProbe()
		if outcome, err := officialCall(probe, s, scope.AppID, true, func(current string) (wxopen.OfficialPublishResult, error) {
			return s.Wx.GetOfficialPublish(probe, current, job.PublishID)
		}); err == nil && (outcome.PublishID == "" || string(outcome.PublishID) == job.PublishID) {
			return s.recordResult(write, job, outcome)
		}
	}
	return job, nil
}

func (s *Service) ageJob(ctx context.Context, job PublishJob) (PublishJob, error) {
	if job.Status != "submitting" || time.Since(job.SubmittedAt) < publishLease {
		return job, nil
	}
	job.Status, job.FailureReason = "unknown", "微信提交结果待核对，请检查「微信已发布」"
	changed, err := s.Jobs.save(ctx, &job)
	if err != nil || changed {
		return job, err
	}
	return s.Jobs.get(ctx, Scope{TenantID: job.tenantID, AppID: job.appID}, job.ID)
}

func (s *Service) ListPublishJobs(ctx context.Context, scope Scope, offset, count int) ([]PublishJob, int, error) {
	jobs, total, err := s.Jobs.list(ctx, scope, offset, count)
	if err != nil {
		return nil, 0, err
	}
	for i, job := range jobs {
		if job.Status == "submitting" && time.Since(job.SubmittedAt) >= publishLease {
			jobs[i].Status = "unknown"
		}
	}
	return jobs, total, nil
}

func (s *Service) GetPublishJob(ctx context.Context, scope Scope, id int64) (PublishJob, error) {
	job, err := s.Jobs.get(ctx, scope, id)
	if err != nil {
		return job, err
	}
	return s.ageJob(ctx, job)
}

func (s *Service) RefreshPublishJob(ctx context.Context, scope Scope, id int64) (PublishJob, error) {
	job, err := s.GetPublishJob(ctx, scope, id)
	if err != nil || job.PublishID == "" {
		return job, err
	}
	outcome, err := officialCall(ctx, s, scope.AppID, true, func(token string) (wxopen.OfficialPublishResult, error) {
		return s.Wx.GetOfficialPublish(ctx, token, job.PublishID)
	})
	if err != nil {
		return job, err
	}
	if outcome.PublishID != "" && string(outcome.PublishID) != job.PublishID {
		return job, ErrPublishRace
	}
	return s.recordResult(ctx, job, outcome)
}

func (s *Service) ResolvePublishJob(ctx context.Context, scope Scope, id int64) (PublishJob, error) {
	job, err := s.GetPublishJob(ctx, scope, id)
	if err != nil {
		return job, err
	}
	return s.resolveJob(ctx, scope, job)
}

func (s *Service) ResolvePublishBlock(ctx context.Context, scope Scope, mediaID string) error {
	job, err := s.Jobs.active(ctx, scope.AppID, mediaID)
	if err != nil {
		return err
	}
	job, err = s.ageJob(ctx, job)
	if err != nil {
		return err
	}
	_, err = s.resolveJob(ctx, scope, job)
	return err
}

func (s *Service) resolveJob(ctx context.Context, scope Scope, job PublishJob) (PublishJob, error) {
	if job.Status != "unknown" || job.ResolvedAt != nil {
		return job, ErrPublishResolve
	}
	if err := scope.Recheck(ctx); err != nil {
		return job, err
	}
	now := time.Now().UTC()
	job.ResolvedAt = &now
	ok, err := s.Jobs.save(ctx, &job)
	if err == nil && !ok {
		err = ErrPublishRace
	}
	return job, err
}

func (s *Service) ListPublished(ctx context.Context, appID string, offset, count int) (wxopen.OfficialPage, error) {
	page, err := officialCall(ctx, s, appID, true, func(token string) (wxopen.OfficialPage, error) {
		return s.Wx.ListOfficialPublished(ctx, token, offset, count)
	})
	for _, item := range page.Items {
		normalizePublishedLinks(item.Content.Articles)
	}
	return page, err
}

func (s *Service) GetPublished(ctx context.Context, appID, id string) (wxopen.OfficialArticleGroup, error) {
	if id == "" {
		return wxopen.OfficialArticleGroup{}, InputError("请选择已发布的图文")
	}
	group, err := officialCall(ctx, s, appID, true, func(token string) (wxopen.OfficialArticleGroup, error) {
		return s.Wx.GetOfficialPublished(ctx, token, id)
	})
	normalizePublishedLinks(group.Articles)
	return group, err
}

func normalizePublishedLinks(group []wxopen.OfficialArticle) {
	for _, article := range group {
		if articleText(article, "article_url") == "" && articleText(article, "url") != "" {
			article["article_url"] = article["url"]
		}
	}
}

func (s *Service) recordResult(ctx context.Context, job PublishJob, outcome wxopen.OfficialPublishResult) (PublishJob, error) {
	scope := Scope{TenantID: job.tenantID, AppID: job.appID}
	for range 3 {
		if !applyPublishResult(&job, outcome) {
			return job, nil
		}
		ok, err := s.Jobs.save(ctx, &job)
		if err != nil || ok {
			return job, err
		}
		job, err = s.Jobs.get(ctx, scope, job.ID)
		if err != nil {
			return job, err
		}
	}
	return job, ErrPublishRace
}

func applyPublishResult(job *PublishJob, result wxopen.OfficialPublishResult) bool {
	statuses := []string{"succeeded", "processing", "failed", "failed", "failed", "deleted", "blocked"}
	if result.Status < 0 || result.Status >= len(statuses) ||
		slices.Contains([]string{"failed", "deleted", "blocked"}, job.Status) ||
		job.Status == "succeeded" && result.Status != 0 && result.Status < 5 {
		return false
	}
	job.Status = statuses[result.Status]
	status := result.Status
	job.WechatStatus = &status
	if result.ArticleID != "" {
		job.ArticleID = result.ArticleID
	}
	job.Failed = result.Failed
	job.FailureReason = map[int]string{2: "原创校验失败", 3: "微信发布失败", 4: "微信审核未通过"}[status]
	for _, item := range result.Detail.Items {
		if item.Index >= 1 && item.Index <= len(job.Articles) && item.URL != "" {
			article := job.Articles[item.Index-1]
			article["article_url"], _ = json.Marshal(item.URL)
		}
	}
	if result.Status != 1 && (job.ResultConfirmedAt == nil || result.Status >= 5) {
		now := time.Now().UTC()
		job.ResultConfirmedAt = &now
	}
	return true
}

func parsePublishEvent(raw []byte) (wxopen.OfficialPublishResult, error) {
	var payload struct {
		Info struct {
			ID        string                          `xml:"publish_id"`
			Status    *int                            `xml:"publish_status"`
			ArticleID string                          `xml:"article_id"`
			Items     []wxopen.OfficialPublishArticle `xml:"article_detail>item"`
			Failed    []int                           `xml:"fail_idx"`
		} `xml:"PublishEventInfo"`
	}
	if err := xml.Unmarshal(raw, &payload); err != nil {
		return wxopen.OfficialPublishResult{}, err
	}
	info := payload.Info
	if info.ID == "" || info.Status == nil {
		return wxopen.OfficialPublishResult{}, nil
	}
	outcome := wxopen.OfficialPublishResult{PublishID: wxopen.OfficialID(info.ID), Status: *info.Status, ArticleID: info.ArticleID, Failed: info.Failed}
	outcome.Detail.Items = info.Items
	return outcome, nil
}

func (s *Service) Handle(ctx context.Context, message *callback.Message) error {
	outcome, err := parsePublishEvent(message.Raw)
	if err != nil || outcome.PublishID == "" {
		return err
	}
	job, err := s.Jobs.byPublishID(ctx, message.AuthorizerAppid, string(outcome.PublishID))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = s.recordResult(ctx, job, outcome)
	return err
}
