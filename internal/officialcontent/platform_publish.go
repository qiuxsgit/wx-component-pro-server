package officialcontent

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func (s *Service) SubmitPlatformPublish(ctx context.Context, scope Scope, id int64, version string) (PublishJob, error) {
	release, err := s.lockDraft(ctx, scope.AppID, localDraftLockKey(id))
	if errors.Is(err, ErrDraftBusy) {
		if draft, getErr := s.GetPlatformDraft(ctx, scope, id); getErr == nil && draft.Revision == version &&
			draft.PublishJobID != 0 && platformPublishing(draft.WechatState) {
			return s.GetPublishJob(ctx, scope, draft.PublishJobID)
		}
	}
	if err != nil {
		return PublishJob{}, err
	}
	defer release()
	draft, err := s.GetPlatformDraft(ctx, scope, id)
	if err != nil {
		return PublishJob{}, err
	}
	if draft.Revision != version || draft.PushedRevision != version || draft.WechatMediaID == "" {
		return PublishJob{}, ErrRevision
	}
	if draft.Locked || platformPublishing(draft.WechatState) {
		return s.GetPublishJob(ctx, scope, draft.PublishJobID)
	}
	if draft.WechatState != "pushed" && draft.WechatState != "publish_failed" {
		return PublishJob{}, ErrDraftBusy
	}
	job, err := s.submitPublish(ctx, scope, draft.WechatMediaID, draft.wechatRevision, &draft)
	if errors.Is(err, ErrRevision) {
		if _, saveErr := s.Jobs.setPushState(ctx, scope, id, "conflict", "微信草稿内容已经变化，请重新核对推送", ""); saveErr != nil {
			return job, saveErr
		}
	}
	return job, err
}

func isMissingWechatDraft(err error) bool {
	var upstream *wxopen.APIError
	return errors.As(err, &upstream) && slices.Contains([]int{40007, 65201, 53600}, upstream.ErrCode)
}

func (s *Service) startMissingPlatformPublishReview(ctx context.Context, scope Scope, draft PlatformDraft) (PublishJob, error) {
	attempt, err := s.Jobs.lastPushForMedia(ctx, scope, draft.ID, draft.WechatMediaID)
	if err != nil {
		return PublishJob{}, err
	}
	if attempt.Version != draft.version || attempt.State != "pushed" {
		return PublishJob{}, ErrRevision
	}
	if err := scope.Recheck(ctx); err != nil {
		return PublishJob{}, err
	}
	pushedAt := time.Unix(draft.LastPushedAt, 0).UTC()
	job := PublishJob{MediaID: draft.WechatMediaID, PlatformDraftID: draft.ID, PlatformRevision: draft.Revision,
		Status: "unknown", Articles: attempt.Articles, SubmittedAt: time.Now().UTC(), PublicationNotBefore: &pushedAt,
		FailureReason: "微信草稿已无法读取，请核对是否已发布",
		tenantID:      scope.TenantID, appID: scope.AppID, revision: draft.wechatRevision}
	err = s.Jobs.create(ctx, &job)
	return job, err
}

func platformPublishState(job *PublishJob) (string, bool) {
	for _, article := range job.Articles {
		if articleText(article, "article_url") != "" {
			return "published", true
		}
	}
	switch job.Status {
	case "succeeded", "deleted", "blocked":
		return "published", true
	case "unknown":
		if job.ResolvedAt != nil {
			return "publish_failed", false
		}
		return "publish_unknown", false
	case "failed":
		return "publish_failed", false
	default:
		return "publishing", false
	}
}

func (s *Service) rejectManagedWechatDraft(ctx context.Context, appID, mediaID string) error {
	if s.Jobs == nil {
		return nil
	}
	var linkedID int64
	err := s.Jobs.db.QueryRowContext(ctx, "SELECT draft_id FROM official_draft_push_link WHERE appid=? AND media_id=?", appID, mediaID).Scan(&linkedID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return ErrManagedDraft
}

func (s *Service) rejectUnlinkedPush(ctx context.Context, scope Scope, draft Draft) error {
	rows, err := s.Jobs.db.QueryContext(ctx, "SELECT "+pushColumns+`
		FROM official_draft_push WHERE appid=? AND media_id='' AND state IN ('pushing','unknown','abandoned')`, scope.AppID)
	if err != nil {
		return err
	}
	attempts, err := matchingPushAttempts(rows, draft)
	if err != nil || len(attempts) == 0 {
		return err
	}
	for offset := 0; ; offset += 20 {
		page, err := s.ListDrafts(ctx, scope.AppID, offset, 20)
		if err != nil {
			return err
		}
		for _, item := range page.Items {
			if item.MediaID != draft.MediaID {
				continue
			}
			stamp := time.Unix(item.Update, 0)
			for _, attempt := range attempts {
				if !stamp.Before(attempt.StartedAt.Add(-2*time.Second)) && !stamp.After(attempt.StartedAt.Add(2*time.Minute)) {
					return ErrManagedDraft
				}
			}
			return nil
		}
		if offset+len(page.Items) >= page.Total || len(page.Items) < 20 {
			return nil
		}
	}
}

func matchingPushAttempts(rows *sql.Rows, draft Draft) ([]pushAttempt, error) {
	defer rows.Close() //nolint:errcheck // Rows.Err reports iteration errors.
	var attempts []pushAttempt
	fingerprints := wechatDraftFingerprints(draft.Articles)
	for rows.Next() {
		attempt, err := scanPush(rows)
		if err != nil {
			return nil, err
		}
		if slices.Equal(fingerprints, wechatDraftFingerprints(attempt.Articles)) {
			attempts = append(attempts, attempt)
		}
	}
	return attempts, rows.Err()
}

func (s *Service) ConfirmPlatformPublish(ctx context.Context, scope Scope, jobID int64, articleID string) (PublishJob, error) {
	job, err := s.GetPublishJob(ctx, scope, jobID)
	if err != nil {
		return job, err
	}
	if job.PlatformDraftID == 0 || job.Status != "unknown" || job.ResolvedAt != nil {
		return job, ErrPublishResolve
	}
	if articleID == "" {
		return job, InputError("请选择已发布的图文")
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	release, err := s.lockDraft(ctx, scope.AppID, "published:"+articleID)
	if err != nil {
		return job, err
	}
	defer release()
	earliest := job.SubmittedAt
	if job.PublicationNotBefore != nil {
		earliest = *job.PublicationNotBefore
	}
	matchingTime, err := s.publishedAfter(ctx, scope.AppID, articleID, earliest.Add(-2*time.Second).Unix())
	if err != nil {
		return job, err
	}
	if !matchingTime {
		return job, InputError("未找到符合本次发布时段的微信图文")
	}
	published, err := s.GetPublished(ctx, scope.AppID, articleID)
	if err != nil {
		return job, err
	}
	if !publishedArticlesMatch(published.Articles, job.Articles) {
		return job, InputError("这组已发布文章和待核对稿件不一致")
	}
	if err := scope.Recheck(ctx); err != nil {
		return job, err
	}
	var used bool
	err = s.Jobs.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM official_publish_job
		WHERE appid=? AND id<>? AND JSON_UNQUOTE(JSON_EXTRACT(payload,'$.article_id'))=?)`, scope.AppID, job.ID, articleID).Scan(&used)
	if err != nil {
		return job, err
	}
	if used {
		return job, InputError("这组已发布文章已关联其他任务")
	}
	result := wxopen.OfficialPublishResult{Status: 0, ArticleID: articleID}
	for i, article := range published.Articles {
		result.Detail.Items = append(result.Detail.Items, wxopen.OfficialPublishArticle{Index: i + 1, URL: articleText(article, "article_url")})
	}
	return s.recordResult(ctx, job, result)
}

func (s *Service) publishedAfter(ctx context.Context, appID, articleID string, earliest int64) (bool, error) {
	for offset := 0; ; offset += 20 {
		page, err := s.ListPublished(ctx, appID, offset, 20)
		if err != nil {
			return false, err
		}
		for _, item := range page.Items {
			if item.ArticleID == articleID {
				return item.Update >= earliest, nil
			}
		}
		if offset+len(page.Items) >= page.Total || len(page.Items) < 20 {
			return false, nil
		}
	}
}

func publishedArticlesMatch(published, sent []wxopen.OfficialArticle) bool {
	if len(published) != len(sent) {
		return false
	}
	for i, article := range published {
		expected := sent[i]
		if len(published) > 1 && articleText(article, "digest") == "" {
			expected = maps.Clone(expected)
			delete(expected, "digest")
		}
		if wechatArticleFingerprint(article) != wechatArticleFingerprint(expected) {
			return false
		}
	}
	return true
}
