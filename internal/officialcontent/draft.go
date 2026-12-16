package officialcontent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type Draft struct {
	CardWarning     string                   `json:"card_warning,omitempty"`
	MediaID         string                   `json:"media_id"`
	Revision        string                   `json:"revision,omitempty"`
	Articles        []wxopen.OfficialArticle `json:"articles"`
	PlatformDraftID int64                    `json:"platform_draft_id,string,omitempty"`
}

type DraftInput struct {
	Articles       []wxopen.OfficialArticle `json:"articles"`
	SourceMediaID  string                   `json:"source_media_id"`
	SourceRevision string                   `json:"source_revision"`
}

type DraftUpdate struct {
	MediaID         string                 `json:"media_id"`
	ArticleRevision string                 `json:"article_revision"`
	Index           int                    `json:"index"`
	Article         wxopen.OfficialArticle `json:"article"`
}

func withoutArticleURLs(article wxopen.OfficialArticle) wxopen.OfficialArticle {
	result := maps.Clone(article)
	for _, key := range []string{"url", "thumb_url", "article_url", "article_revision", "idx", "is_deleted"} {
		delete(result, key)
	}
	return result
}

func articleRevision(article wxopen.OfficialArticle) string {
	return revision(withoutArticleURLs(article))
}

func revision(value any) string {
	b, _ := json.Marshal(value) // only WeChat JSON and validated text enter this function
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func formatDraft(mediaID string, articles []wxopen.OfficialArticle) Draft {
	result := Draft{MediaID: mediaID, Articles: make([]wxopen.OfficialArticle, len(articles))}
	versions := make([]string, len(articles))
	for i, article := range articles {
		versions[i] = articleRevision(article)
		result.Articles[i] = maps.Clone(article)
		result.Articles[i]["article_revision"], _ = json.Marshal(versions[i])
	}
	result.Revision = revision(append([]string{mediaID}, versions...))
	return result
}

func articleText(article wxopen.OfficialArticle, key string) string {
	var text string
	_ = json.Unmarshal(article[key], &text)
	return text
}

func mergeArticle(current, update wxopen.OfficialArticle) wxopen.OfficialArticle {
	merged := withoutArticleURLs(current)
	if merged == nil {
		merged = make(wxopen.OfficialArticle)
	}
	for _, key := range []string{"title", "author", "digest", "content", "content_source_url", "thumb_media_id", "need_open_comment", "only_fans_can_comment"} {
		if value, ok := update[key]; ok {
			merged[key] = value
		}
	}
	if articleText(merged, "thumb_media_id") != articleText(current, "thumb_media_id") {
		delete(merged, "pic_crop_235_1")
		delete(merged, "pic_crop_1_1")
		delete(merged, "cover_info")
	}
	return merged
}

func validateArticle(article wxopen.OfficialArticle) error {
	if kind := articleText(article, "article_type"); kind != "" && kind != "news" {
		return InputError("这篇微信图片消息可在微信公众平台编辑")
	}
	for _, key := range []string{"title", "content", "thumb_media_id"} {
		if strings.TrimSpace(articleText(article, key)) == "" {
			return InputError("每篇文章都需要填写标题、正文并选择封面")
		}
	}
	if utf8.RuneCountInString(articleText(article, "title")) > 32 || utf8.RuneCountInString(articleText(article, "author")) > 16 || utf8.RuneCountInString(articleText(article, "digest")) > 128 {
		return InputError("标题、作者或摘要超出微信长度限制")
	}
	body := articleText(article, "content")
	if len(body) > 1<<20 || utf8.RuneCountInString(body) > 20000 || len(articleText(article, "content_source_url")) > 1024 {
		return InputError("正文或阅读原文链接超出微信长度限制")
	}
	return nil
}

func (s *Service) ListDrafts(ctx context.Context, appID string, offset, limit int) (wxopen.OfficialPage, error) {
	return officialCall(ctx, s, appID, false, func(token string) (wxopen.OfficialPage, error) {
		return s.Wx.ListOfficialDrafts(ctx, token, offset, limit)
	})
}

func (s *Service) GetDraft(ctx context.Context, appID, id string) (Draft, error) {
	if id == "" {
		return Draft{}, InputError("请选择草稿")
	}
	out, err := officialCall(ctx, s, appID, false, func(token string) (wxopen.OfficialArticleGroup, error) {
		return s.Wx.GetOfficialDraft(ctx, token, id)
	})
	if err != nil {
		return Draft{}, err
	}
	return formatDraft(id, out.Articles), nil
}

func (s *Service) lockDraft(ctx context.Context, appID, id string) (func(), error) {
	key := "wxcp:oa:draft:" + revision([]string{appID, id})
	lock := rand.Text()
	locked, err := s.Cache.SetNX(ctx, key, lock, 45*time.Second)
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, ErrDraftBusy
	}
	return func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = s.Cache.ReleaseLock(cleanup, key, lock)
	}, nil
}

func (s *Service) checkDraftIdle(ctx context.Context, appID, id string) error {
	if s.Jobs == nil {
		return nil
	}
	_, err := s.Jobs.active(ctx, appID, id)
	if err == nil {
		return ErrDraftBusy
	}
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (s *Service) CreateDraft(ctx context.Context, scope Scope, input DraftInput) (Draft, error) {
	if len(input.Articles) < 1 || len(input.Articles) > 8 {
		return Draft{}, InputError("每组草稿可保存 1 至 8 篇文章")
	}
	ctx, cancel := context.WithTimeout(ctx, 32*time.Second)
	defer cancel()
	var original Draft
	if input.SourceMediaID != "" {
		release, err := s.lockDraft(ctx, scope.AppID, input.SourceMediaID)
		if err != nil {
			return Draft{}, err
		}
		defer release()
		if err := s.rejectManagedWechatDraft(ctx, scope.AppID, input.SourceMediaID); err != nil {
			return Draft{}, err
		}
		original, err = s.GetDraft(ctx, scope.AppID, input.SourceMediaID)
		if err != nil {
			return Draft{}, err
		}
		if original.Revision != input.SourceRevision || len(input.Articles) <= len(original.Articles) {
			return Draft{}, ErrRevision
		}
	}
	articles := make([]wxopen.OfficialArticle, len(input.Articles))
	for i, edit := range input.Articles {
		var base wxopen.OfficialArticle
		if i < len(original.Articles) {
			base = original.Articles[i]
		}
		articles[i] = mergeArticle(base, edit)
		if _, edited := edit["content"]; edited {
			if err := prepareWechatCards(articles[i]); err != nil {
				return Draft{}, err
			}
		}
		if err := validateArticle(articles[i]); err != nil {
			return Draft{}, err
		}
	}
	out, err := officialCall(ctx, s, scope.AppID, false, func(token string) (wxopen.OfficialUpload, error) {
		if err := scope.Recheck(ctx); err != nil {
			return wxopen.OfficialUpload{}, err
		}
		return s.Wx.CreateOfficialDraft(ctx, token, articles)
	})
	if err != nil {
		return Draft{}, err
	}
	return s.readSavedDraft(ctx, scope, out.MediaID, articles, 0), nil
}

func (s *Service) readSavedDraft(ctx context.Context, scope Scope, id string, sent []wxopen.OfficialArticle, offset int) Draft {
	draft, err := s.GetDraft(ctx, scope.AppID, id)
	if err != nil {
		draft = Draft{MediaID: id}
	}
	draft.CardWarning = cardWarning(sent, draft.Articles, offset)
	return draft
}

func (s *Service) UpdateDraft(ctx context.Context, scope Scope, input DraftUpdate) (Draft, error) {
	ctx, cancel := context.WithTimeout(ctx, 32*time.Second)
	defer cancel()
	release, err := s.lockDraft(ctx, scope.AppID, input.MediaID)
	if err != nil {
		return Draft{}, err
	}
	defer release()
	if err := s.rejectManagedWechatDraft(ctx, scope.AppID, input.MediaID); err != nil {
		return Draft{}, err
	}
	if err := s.checkDraftIdle(ctx, scope.AppID, input.MediaID); err != nil {
		return Draft{}, err
	}
	draft, err := s.GetDraft(ctx, scope.AppID, input.MediaID)
	if err != nil {
		return Draft{}, err
	}
	if input.Index < 0 || input.Index >= len(draft.Articles) || articleText(draft.Articles[input.Index], "article_revision") != input.ArticleRevision {
		return Draft{}, ErrRevision
	}
	article := mergeArticle(draft.Articles[input.Index], input.Article)
	if _, edited := input.Article["content"]; edited {
		if err := prepareWechatCards(article); err != nil {
			return Draft{}, err
		}
	}
	if err := validateArticle(article); err != nil {
		return Draft{}, err
	}
	_, err = officialCall(ctx, s, scope.AppID, false, func(token string) (struct{}, error) {
		if err := scope.Recheck(ctx); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.Wx.UpdateOfficialDraft(ctx, token, input.MediaID, input.Index, article)
	})
	if err != nil {
		return Draft{}, err
	}
	return s.readSavedDraft(ctx, scope, input.MediaID, []wxopen.OfficialArticle{article}, input.Index), nil
}

func (s *Service) DeleteDraft(ctx context.Context, scope Scope, id, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	release, err := s.lockDraft(ctx, scope.AppID, id)
	if err != nil {
		return err
	}
	defer release()
	if err := s.rejectManagedWechatDraft(ctx, scope.AppID, id); err != nil {
		return err
	}
	if err := s.checkDraftIdle(ctx, scope.AppID, id); err != nil {
		return err
	}
	draft, err := s.GetDraft(ctx, scope.AppID, id)
	if err != nil {
		return err
	}
	if draft.Revision != version {
		return ErrRevision
	}
	_, err = officialCall(ctx, s, scope.AppID, false, func(token string) (struct{}, error) {
		if err := scope.Recheck(ctx); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.Wx.DeleteOfficialDraft(ctx, token, id)
	})
	return err
}
