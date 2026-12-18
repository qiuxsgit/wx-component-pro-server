package officialcontent

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const platformPushTimeout = 40 * time.Second

type pushAttempt struct {
	ID        int64
	Version   int64
	MediaID   string
	State     string
	StartedAt time.Time
	Articles  []wxopen.OfficialArticle
	Baseline  []string
}

func platformWechatArticle(article PlatformArticle) wxopen.OfficialArticle {
	out := make(wxopen.OfficialArticle)
	for key, value := range map[string]any{
		"title": article.Title, "author": article.Author, "digest": article.Digest,
		"content": article.Content, "content_source_url": article.ContentSourceURL, "thumb_media_id": article.ThumbMediaID,
		"need_open_comment": article.NeedOpenComment, "only_fans_can_comment": article.OnlyFansCanComment,
	} {
		out[key], _ = json.Marshal(value)
	}
	return out
}

func canonicalWechatBody(body string) string {
	return normalizeWechatBody(body, false)
}

// Ignore presentation only across the write boundary. Keep stored WeChat
// fingerprints strict so later edits on WeChat are still detected.
func readbackBody(body string) string {
	return normalizeWechatBody(body, true)
}

func readbackAttributes(node *html.Node) []html.Attribute {
	return slices.DeleteFunc(node.Attr, func(a html.Attribute) bool {
		switch node.Data {
		case "img":
			return a.Key != "src"
		case "a":
			if a.Key == "href" {
				return a.Val == ""
			}
			return a.Key != miniApp && a.Key != miniPath
		case miniTag:
			return a.Key != miniApp && a.Key != miniPath && a.Key != miniCover && a.Key != "data-miniprogram-title"
		}
		return a.Key == "style" || a.Key == "class" || a.Key == "id"
	})
}

func normalizeWechatBody(body string, readback bool) string {
	root := parsePlatformHTML(body)
	validImage := wechatContentImage
	if readback {
		validImage = validAvatar
	}
	_ = walkPlatformImages(root, func(node *html.Node) error {
		if lazy := platformAttribute(node, "data-src"); lazy != "" && validImage(lazy) {
			node.Attr = slices.DeleteFunc(node.Attr, func(attr html.Attribute) bool { return attr.Key == "src" || attr.Key == "data-src" })
			node.Attr = append(node.Attr, html.Attribute{Key: "src", Val: lazy})
		}
		return nil
	})
	var normalize func(*html.Node)
	normalize = func(parent *html.Node) {
		for child := parent.FirstChild; child != nil; {
			next := child.NextSibling
			if child.Type != html.ElementNode {
				if child.Type == html.CommentNode {
					parent.RemoveChild(child)
				}
				child = next
				continue
			}
			normalize(child)
			if readback {
				child.Attr = readbackAttributes(child)
			}
			switch child.Data {
			case "b":
				child.Data, child.DataAtom = "strong", 0
			case "i":
				child.Data, child.DataAtom = "em", 0
			case "section", "span":
				if len(child.Attr) == 0 && (child.Data == "section" || readback) {
					for child.FirstChild != nil {
						node := child.FirstChild
						child.RemoveChild(node)
						parent.InsertBefore(node, child)
					}
					parent.RemoveChild(child)
				}
			case "img", miniTag:
				for i, attr := range child.Attr {
					if (attr.Key == "src" || attr.Key == miniCover) && attr.Val != "" && validImage(attr.Val) {
						address, _ := url.Parse(attr.Val)
						query := address.Query()
						for _, key := range []string{"wxfrom", "from", "wx_lazy", "tp"} {
							query.Del(key)
						}
						address.RawQuery = query.Encode()
						child.Attr[i].Val = address.String()
					}
				}
			}
			slices.SortFunc(child.Attr, func(a, b html.Attribute) int { return strings.Compare(a.Key, b.Key) })
			child = next
		}
	}
	normalize(root)
	return strings.TrimSpace(renderPlatformHTML(root))
}

func wechatArticleFields(article wxopen.OfficialArticle) []string {
	values := make([]string, 0, 9)
	for _, field := range []string{"title", "author", "digest", "content_source_url", "thumb_media_id"} {
		values = append(values, strings.TrimSpace(articleText(article, field)))
	}
	for _, field := range []string{"need_open_comment", "only_fans_can_comment"} {
		var val int
		_ = json.Unmarshal(article[field], &val)
		values = append(values, strconv.Itoa(val))
	}
	return values
}

func matchesReadback(sent, got wxopen.OfficialArticle) bool {
	return slices.Equal(wechatArticleFields(sent), wechatArticleFields(got)) &&
		readbackBody(articleText(sent, "content")) == readbackBody(articleText(got, "content"))
}

func wechatArticleFingerprint(article wxopen.OfficialArticle) string {
	return revision(append(wechatArticleFields(article), canonicalWechatBody(articleText(article, "content"))))
}

func wechatDraftFingerprints(articles []wxopen.OfficialArticle) []string {
	result := make([]string, len(articles))
	for i, article := range articles {
		result[i] = wechatArticleFingerprint(article)
	}
	return result
}

func pushCandidateMatches(attempt pushAttempt, item wxopen.OfficialItem) bool {
	stamp := time.Unix(item.Update, 0)
	return !stamp.Before(attempt.StartedAt.Add(-2*time.Second)) && !stamp.After(attempt.StartedAt.Add(2*time.Minute)) &&
		slices.EqualFunc(attempt.Articles, item.Content.Articles, matchesReadback)
}

func localDraftLockKey(id int64) string { return "platform:" + strconv.FormatInt(id, 10) }

func (s *Service) PushPlatformDraft(ctx context.Context, scope Scope, id int64, version string, forceNew bool) (PlatformDraft, error) {
	ctx, cancel := context.WithTimeout(ctx, platformPushTimeout)
	defer cancel()
	release, err := s.lockDraft(ctx, scope.AppID, localDraftLockKey(id))
	if err != nil {
		return PlatformDraft{}, err
	}
	defer release()
	draft, err := s.GetPlatformDraft(ctx, scope, id)
	if err != nil {
		return draft, err
	}
	if draft.Locked || platformPublishing(draft.WechatState) {
		return draft, ErrDraftBusy
	}
	if draft.Revision != version {
		return draft, ErrRevision
	}
	if draft.PushedRevision == version && draft.WechatState == "pushed" && !forceNew {
		return draft, nil
	}
	if draft.WechatState == "pushing" || draft.WechatState == "unknown" {
		return s.markPushNeedsReview(ctx, scope, draft)
	}
	if draft.WechatState == "conflict" && !forceNew {
		return draft, nil
	}

	mediaID := draft.WechatMediaID
	var current []string
	var previous pushAttempt
	if forceNew {
		mediaID = ""
	}
	if mediaID != "" {
		remote, err := s.GetDraft(ctx, scope.AppID, mediaID)
		if err != nil {
			return s.Jobs.setPushState(ctx, scope, id, "conflict", "暂时无法核对微信草稿，请核对后选择推送为新稿", "")
		}
		current = wechatDraftFingerprints(remote.Articles)
		previous, err = s.Jobs.lastPushForMedia(ctx, scope, id, mediaID)
		if err != nil {
			return draft, err
		}
		if !canUpdatePlatformWechat(current, remote.Articles, previous) {
			return s.Jobs.setPushState(ctx, scope, id, "conflict", "微信草稿内容已变化，请核对后选择推送为新稿", "")
		}
		if len(current) != len(draft.Articles) {
			mediaID, current = "", nil
		}
	}

	articles := make([]wxopen.OfficialArticle, len(draft.Articles))
	for i, local := range draft.Articles {
		value, err := s.preparePushArticle(ctx, scope, id, local)
		if err != nil {
			var input InputError
			message := "图片或草稿准备失败，请核对后重试"
			if errors.As(err, &input) {
				message = input.Error()
			}
			return s.Jobs.setPushState(ctx, scope, id, "failed", message, local.ID)
		}
		articles[i] = value
	}

	attempt := pushAttempt{Version: draft.version, MediaID: mediaID, State: "pushing", StartedAt: time.Now().UTC(),
		Articles: articles, Baseline: current}
	if err := s.Jobs.startPush(ctx, scope, id, &attempt); err != nil {
		return draft, err
	}
	return s.sendPlatformPush(ctx, scope, draft, attempt, previous)
}

func canUpdatePlatformWechat(current []string, remote []wxopen.OfficialArticle, prior pushAttempt) bool {
	if slices.Equal(current, prior.Baseline) {
		return true
	}
	if prior.State == "pushed" || len(current) != len(prior.Baseline) || len(current) != len(prior.Articles) {
		return false
	}
	for i, fingerprint := range current {
		if fingerprint != prior.Baseline[i] && !matchesReadback(prior.Articles[i], remote[i]) {
			return false
		}
	}
	return true
}

func (s *Service) preparePushArticle(ctx context.Context, scope Scope, draftID int64, local PlatformArticle) (wxopen.OfficialArticle, error) {
	check := local
	if check.CoverAssetID != "" {
		check.ThumbMediaID = "local-cover"
	}
	if err := validateArticle(platformWechatArticle(check)); err != nil {
		return nil, err
	}
	root := parsePlatformHTML(local.Content)
	if err := walkPlatformImages(root, func(node *html.Node) error {
		id := platformAssetID(node)
		if id == 0 {
			return nil
		}
		mapping, err := s.platformBodyImage(ctx, scope, id)
		if err != nil {
			return err
		}
		node.Attr = slices.DeleteFunc(node.Attr, func(attr html.Attribute) bool { return attr.Key == "data-draft-asset" })
		key := "src"
		if node.Data == miniTag {
			key = miniCover
		}
		node.Attr = append(node.Attr, html.Attribute{Key: key, Val: mapping})
		return nil
	}); err != nil {
		return nil, err
	}
	renderWechatCards(root)
	renderWechatPresets(root)
	local.Content = renderPlatformHTML(root)
	if local.CoverAssetID != "" {
		id, _ := strconv.ParseInt(local.CoverAssetID, 10, 64)
		mapping, err := s.platformCoverMedia(ctx, scope, draftID, local.ID, id)
		if err != nil {
			return nil, err
		}
		local.ThumbMediaID = mapping
	}
	out := platformWechatArticle(local)
	return out, validateArticle(out)
}

func (s *Service) platformBodyImage(ctx context.Context, scope Scope, id int64) (string, error) {
	asset, err := s.DraftAsset(ctx, scope, id)
	if err != nil {
		return "", err
	}
	mapped, err := s.Jobs.platformAssetMapping(ctx, scope.AppID, asset, "")
	if err == nil {
		return mapped, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	lock, err := s.lockDraft(ctx, scope.AppID, "media:"+revision([]any{asset.GFSOrigin, asset.GFSFileID, ""}))
	if err != nil {
		return "", err
	}
	defer lock()
	mapped, err = s.Jobs.platformAssetMapping(ctx, scope.AppID, asset, "")
	if !errors.Is(err, sql.ErrNoRows) {
		return mapped, err
	}
	uploaded, err := s.uploadWechatDraftImage(ctx, scope, id, true)
	if err != nil {
		return "", err
	}
	if !wechatContentImage(uploaded.URL) {
		return "", errors.New("微信未返回图片素材")
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return uploaded.URL, s.Jobs.savePlatformBodyMapping(saveCtx, scope.AppID, asset, uploaded.URL)
}

func (s *Service) platformCoverMedia(ctx context.Context, scope Scope, draftID int64, articleID string, id int64) (string, error) {
	asset, err := s.DraftAsset(ctx, scope, id)
	if err != nil {
		return "", err
	}
	previous, err := s.Jobs.platformCoverUpload(ctx, scope, draftID, articleID)
	if err != nil {
		return "", err
	}
	if previous.GFSOrigin == asset.GFSOrigin && previous.GFSFileID == asset.GFSFileID && previous.MediaID != "" {
		return previous.MediaID, nil
	}
	var mediaID string
	if previous.MediaID == "" {
		// Older versions recorded covers in the shared mapping table. Carry the current cover forward on first use.
		mediaID, err = s.Jobs.platformAssetMapping(ctx, scope.AppID, asset, articleID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	if mediaID == "" {
		uploaded, err := s.uploadWechatDraftImage(ctx, scope, id, false)
		if err != nil {
			return "", err
		}
		mediaID = uploaded.MediaID
	}
	if mediaID == "" {
		return "", errors.New("微信未返回封面素材")
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return mediaID, s.Jobs.savePlatformCoverUpload(saveCtx, scope, draftID, articleID, asset, mediaID)
}

func (s *Service) uploadWechatDraftImage(ctx context.Context, scope Scope, id int64, inline bool) (wxopen.OfficialUpload, error) {
	data, kind, err := s.ReadDraftAsset(ctx, scope, id)
	if err != nil {
		return wxopen.OfficialUpload{}, err
	}
	name := "draft.jpg"
	if kind == "image/png" {
		name = "draft.png"
	}
	if inline {
		data, name, err = inlineWechatImage(data, name)
		if err != nil {
			return wxopen.OfficialUpload{}, err
		}
	}
	return s.UploadMaterial(ctx, scope, MaterialUpload{Kind: "image", Name: name, Size: int64(len(data)), File: bytes.NewReader(data)}, inline)
}

func inlineWechatImage(data []byte, name string) ([]byte, string, error) {
	const limit = 1 << 20
	if len(data) <= limit {
		return data, name, nil
	}
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", InputError("正文图片无法转换，请换一张图片")
	}
	bounds := source.Bounds()
	largest := max(bounds.Dx(), bounds.Dy(), 1400)
	width := max(1, bounds.Dx()*1400/largest)
	height := max(1, bounds.Dy()*1400/largest)
	output := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			r, g, b, a := source.At(bounds.Min.X+x*bounds.Dx()/width, bounds.Min.Y+y*bounds.Dy()/height).RGBA()
			i := output.PixOffset(x, y)
			output.Pix[i], output.Pix[i+1], output.Pix[i+2] = byte((r+0xffff-a)>>8), byte((g+0xffff-a)>>8), byte((b+0xffff-a)>>8)
			output.Pix[i+3] = 255
		}
	}
	var encoded bytes.Buffer
	for _, quality := range []int{80, 60} {
		encoded.Reset()
		if err := jpeg.Encode(&encoded, output, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", err
		}
		if encoded.Len() <= limit {
			return encoded.Bytes(), "draft.jpg", nil
		}
	}
	return nil, "", InputError("正文图片转换后超过微信大小限制，请换一张图片")
}

func (s *Service) sendPlatformPush(ctx context.Context, scope Scope, draft PlatformDraft, attempt, previous pushAttempt) (PlatformDraft, error) {
	if scope.Recheck != nil {
		if err := scope.Recheck(ctx); err != nil {
			return s.finishPush(ctx, scope, draft.ID, attempt, "failed", err.Error(), "")
		}
	}
	if attempt.MediaID == "" {
		out, err := officialCall(ctx, s, scope.AppID, false, func(token string) (wxopen.OfficialUpload, error) {
			return s.Wx.CreateOfficialDraft(ctx, token, attempt.Articles)
		})
		var definite *wxopen.APIError
		if errors.As(err, &definite) || errors.Is(err, ErrReauthorize) || errors.Is(err, ErrPermission) {
			return s.finishPush(ctx, scope, draft.ID, attempt, "failed", "微信拒绝创建草稿，请检查公众号权限与内容", "")
		}
		if err != nil || out.MediaID == "" {
			return s.finishPush(ctx, scope, draft.ID, attempt, "unknown", "创建结果待核对，请先查看微信草稿", "")
		}
		attempt.MediaID = out.MediaID
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		err = s.Jobs.attachPushMedia(saveCtx, scope, draft.ID, attempt)
		cancel()
		if err != nil {
			return draft, err
		}
	} else {
		target := wechatDraftFingerprints(attempt.Articles)
		for i, article := range attempt.Articles {
			// A confirmed write may have been reformatted by WeChat. Compare
			// local versions to avoid sending an unchanged article again.
			confirmed := previous.State == "pushed" || attempt.Baseline[i] != previous.Baseline[i]
			if attempt.Baseline[i] == target[i] || confirmed && wechatArticleFingerprint(previous.Articles[i]) == target[i] {
				continue
			}
			_, err := officialCall(ctx, s, scope.AppID, false, func(token string) (struct{}, error) {
				return struct{}{}, s.Wx.UpdateOfficialDraft(ctx, token, attempt.MediaID, i, article)
			})
			if err != nil {
				return s.finishPush(ctx, scope, draft.ID, attempt, "partial", "微信稿内容不一致，请重试推送", draft.Articles[i].ID)
			}
		}
	}
	remote, err := s.GetDraft(ctx, scope.AppID, attempt.MediaID)
	if err != nil || len(remote.Articles) != len(attempt.Articles) {
		return s.finishPush(ctx, scope, draft.ID, attempt, "unknown", "微信草稿回读待核对", "")
	}
	if !slices.EqualFunc(attempt.Articles, remote.Articles, matchesReadback) {
		if warning := cardWarning(attempt.Articles, remote.Articles, 0); warning != "" {
			return s.finishPush(ctx, scope, draft.ID, attempt, "conflict", warning, "")
		}
		return s.finishPush(ctx, scope, draft.ID, attempt, "conflict", "微信回读的草稿与本次推送内容不一致", "")
	}
	attempt.Baseline = wechatDraftFingerprints(remote.Articles)
	return s.finishPush(ctx, scope, draft.ID, attempt, "pushed", "", "")
}

func (s *Service) finishPush(ctx context.Context, scope Scope, id int64, attempt pushAttempt, state, message, articleID string) (PlatformDraft, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return s.Jobs.finishPlatformPush(ctx, scope, id, attempt, state, message, articleID)
}

func (s *Service) markPushNeedsReview(ctx context.Context, scope Scope, draft PlatformDraft) (PlatformDraft, error) {
	return s.Jobs.setPushState(ctx, scope, draft.ID, "unknown", "推送结果待核对，请先查看微信草稿", "")
}

func (s *Service) ResolvePlatformPush(ctx context.Context, scope Scope, id int64, mediaID string) (PlatformDraft, error) {
	ctx, cancel := context.WithTimeout(ctx, platformPushTimeout)
	defer cancel()
	release, err := s.lockDraft(ctx, scope.AppID, localDraftLockKey(id))
	if err != nil {
		return PlatformDraft{}, err
	}
	defer release()
	draft, err := s.GetPlatformDraft(ctx, scope, id)
	if err != nil {
		return draft, err
	}
	if draft.WechatState != "unknown" && draft.WechatState != "pushing" {
		return draft, ErrPublishResolve
	}
	attempt, err := s.Jobs.latestPlatformPush(ctx, scope, id)
	if err != nil {
		return draft, err
	}
	if mediaID == "" {
		return s.finishPush(ctx, scope, id, attempt, "abandoned", "", "")
	}
	if attempt.MediaID != "" && attempt.MediaID != mediaID {
		return draft, InputError("请选择该次推送对应的微信草稿")
	}
	matches, err := s.findPlatformPushMatches(ctx, scope, attempt)
	if err != nil {
		return draft, err
	}
	if len(matches) != 1 || matches[0].MediaID != mediaID {
		return draft, InputError("当前微信草稿无法和这次推送唯一匹配")
	}
	attempt.Baseline = wechatDraftFingerprints(matches[0].Content.Articles)
	attempt.MediaID = mediaID
	return s.finishPush(ctx, scope, id, attempt, "pushed", "", "")
}

func (s *Service) findPlatformPushMatches(ctx context.Context, scope Scope, attempt pushAttempt) ([]wxopen.OfficialItem, error) {
	if attempt.MediaID != "" {
		draft, err := s.GetDraft(ctx, scope.AppID, attempt.MediaID)
		if err != nil {
			return nil, err
		}
		if slices.EqualFunc(attempt.Articles, draft.Articles, matchesReadback) {
			return []wxopen.OfficialItem{{MediaID: draft.MediaID, Content: wxopen.OfficialArticleGroup{Articles: draft.Articles}}}, nil
		}
		return nil, nil
	}
	var matches []wxopen.OfficialItem
	for offset := 0; ; offset += 20 {
		page, err := s.ListDrafts(ctx, scope.AppID, offset, 20)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			stamp := time.Unix(item.Update, 0)
			if stamp.Before(attempt.StartedAt.Add(-2*time.Second)) || stamp.After(attempt.StartedAt.Add(2*time.Minute)) {
				continue
			}
			draft, err := s.GetDraft(ctx, scope.AppID, item.MediaID)
			if err != nil {
				return nil, fmt.Errorf("核对微信草稿: %w", err)
			}
			item.Content.Articles = draft.Articles
			if pushCandidateMatches(attempt, item) {
				matches = append(matches, item)
			}
		}
		if offset+len(page.Items) >= page.Total || len(page.Items) < 20 || len(matches) > 1 {
			return matches, nil
		}
	}
}
