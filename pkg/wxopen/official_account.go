package wxopen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
)

// OfficialArticle keeps fields written by the WeChat editor when a draft is updated.
type OfficialArticle map[string]json.RawMessage

type OfficialArticleGroup struct {
	Articles []OfficialArticle `json:"news_item"`
}

type OfficialItem struct {
	MediaID   string               `json:"media_id,omitempty"`
	ArticleID string               `json:"article_id,omitempty"`
	Name      string               `json:"name,omitempty"`
	Update    int64                `json:"update_time"`
	URL       string               `json:"url,omitempty"`
	Content   OfficialArticleGroup `json:"content"`
}

type OfficialPage struct {
	Items []OfficialItem `json:"item"`
	Total int            `json:"total_count"`
}

type OfficialUpload struct {
	MediaID string `json:"media_id"`
	URL     string `json:"url"`
}

type OfficialMaterial struct {
	OfficialArticleGroup
	Title       string `json:"title"`
	Description string `json:"description"`
	DownloadURL string `json:"down_url"`
	Bytes       []byte `json:"-"`
	ContentType string `json:"-"`
}

// OfficialID preserves a WeChat ID whether it is encoded as a number or a string.
type OfficialID string

func (id *OfficialID) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, (*string)(id))
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*id = OfficialID(n.String())
	return nil
}

type OfficialPublishTicket struct {
	PublishID     OfficialID `json:"publish_id"`
	MessageDataID OfficialID `json:"msg_data_id"`
	Code          int        `json:"errcode"`
	Message       string     `json:"errmsg"`
}

type OfficialPublishArticle struct {
	Index int    `json:"idx" xml:"idx"`
	URL   string `json:"article_url" xml:"article_url"`
}

type OfficialPublishResult struct {
	PublishID OfficialID `json:"publish_id"`
	Status    int        `json:"publish_status"`
	ArticleID string     `json:"article_id"`
	Failed    []int      `json:"fail_idx"`
	Detail    struct {
		Items []OfficialPublishArticle `json:"item"`
	} `json:"article_detail"`
}

func (c *Client) officialJSON(ctx context.Context, token, endpoint string, input, output any) error {
	return c.PostJSON(ctx, "/cgi-bin/"+endpoint, url.Values{"access_token": {token}}, input, output)
}

func (c *Client) ListOfficialMaterials(ctx context.Context, token, kind string, offset, count int) (OfficialPage, error) {
	var page OfficialPage
	err := c.officialJSON(ctx, token, "material/batchget_material", map[string]any{"type": kind, "offset": offset, "count": count}, &page)
	return page, err
}

// ErrInvalidMaterial 表示明确不可用或内容无效的素材，区别于网络中断和上游临时故障。
var ErrInvalidMaterial = errors.New("微信素材不可用")

func (c *Client) GetOfficialMaterial(ctx context.Context, token, id string) (OfficialMaterial, error) {
	b, err := json.Marshal(map[string]string{"media_id": id})
	if err != nil {
		return OfficialMaterial{}, err
	}
	endpoint := c.baseURL + "/cgi-bin/material/get_material?" + url.Values{"access_token": {token}}.Encode()
	b, mimeType, err := c.officialMedia(ctx, c.hc, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return OfficialMaterial{}, err
	}
	var out OfficialMaterial
	if raw := bytes.TrimSpace(b); len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &out); err != nil {
			return OfficialMaterial{}, fmt.Errorf("解析微信永久素材: %w: %w", ErrInvalidMaterial, err)
		}
		return out, nil
	}
	out.Bytes, out.ContentType = b, mimeType
	return out, nil
}

func (c *Client) DeleteOfficialMaterial(ctx context.Context, token, id string) error {
	return c.officialJSON(ctx, token, "material/del_material", map[string]string{"media_id": id}, nil)
}

func (c *Client) UploadOfficialMaterial(ctx context.Context, token, kind, name, title, introduction string, file io.Reader) (OfficialUpload, error) {
	return c.officialMultipart(ctx, token, kind, name, title, introduction, "/cgi-bin/material/add_material", file)
}

func (c *Client) UploadOfficialArticleImage(ctx context.Context, token, name string, file io.Reader) (OfficialUpload, error) {
	return c.officialMultipart(ctx, token, "", name, "", "", "/cgi-bin/media/uploadimg", file)
}

func (c *Client) officialMultipart(ctx context.Context, token, kind, name, title, introduction, endpoint string, file io.Reader) (OfficialUpload, error) {
	var body bytes.Buffer
	var out OfficialUpload
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("media", name)
	if err != nil {
		return out, err
	}
	if _, err := io.Copy(part, file); err != nil {
		return out, err
	}
	q := url.Values{"access_token": {token}}
	if kind != "" {
		q.Set("type", kind)
	}
	if kind == "video" {
		desc, err := json.Marshal(map[string]string{"title": title, "introduction": introduction})
		if err != nil {
			return out, err
		}
		if err := w.WriteField("description", string(desc)); err != nil {
			return out, err
		}
	}
	if err := w.Close(); err != nil {
		return out, err
	}
	err = c.do(ctx, http.MethodPost, endpoint, q, &body, w.FormDataContentType(), &out)
	return out, err
}

func (c *Client) ListOfficialDrafts(ctx context.Context, token string, offset, count int) (OfficialPage, error) {
	return c.officialArticleList(ctx, token, "draft/batchget", offset, count)
}

func (c *Client) ListOfficialPublished(ctx context.Context, token string, offset, count int) (OfficialPage, error) {
	return c.officialArticleList(ctx, token, "freepublish/batchget", offset, count)
}

func (c *Client) officialArticleList(ctx context.Context, token, endpoint string, offset, count int) (OfficialPage, error) {
	var page OfficialPage
	err := c.officialJSON(ctx, token, endpoint, map[string]int{"offset": offset, "count": count, "no_content": 1}, &page)
	return page, err
}

func (c *Client) GetOfficialDraft(ctx context.Context, token, id string) (OfficialArticleGroup, error) {
	var group OfficialArticleGroup
	err := c.officialJSON(ctx, token, "draft/get", map[string]string{"media_id": id}, &group)
	return group, err
}

func (c *Client) GetOfficialPublished(ctx context.Context, token, id string) (OfficialArticleGroup, error) {
	var group OfficialArticleGroup
	err := c.officialJSON(ctx, token, "freepublish/getarticle", map[string]string{"article_id": id}, &group)
	return group, err
}

func (c *Client) CreateOfficialDraft(ctx context.Context, token string, articles []OfficialArticle) (OfficialUpload, error) {
	var out OfficialUpload
	err := c.officialJSON(ctx, token, "draft/add", map[string][]OfficialArticle{"articles": articles}, &out)
	return out, err
}

func (c *Client) UpdateOfficialDraft(ctx context.Context, token, id string, index int, article OfficialArticle) error {
	return c.officialJSON(ctx, token, "draft/update", map[string]any{"media_id": id, "index": index, "articles": article}, nil)
}

func (c *Client) DeleteOfficialDraft(ctx context.Context, token, id string) error {
	return c.officialJSON(ctx, token, "draft/delete", map[string]string{"media_id": id}, nil)
}

func (c *Client) SubmitOfficialPublish(ctx context.Context, token, id string) (OfficialPublishTicket, error) {
	var ticket OfficialPublishTicket
	err := c.officialJSON(ctx, token, "freepublish/submit", map[string]string{"media_id": id}, &ticket)
	return ticket, err
}

func (c *Client) GetOfficialPublish(ctx context.Context, token, id string) (OfficialPublishResult, error) {
	var response struct {
		OfficialPublishResult
		Status *int `json:"publish_status"`
	}
	err := c.officialJSON(ctx, token, "freepublish/get", map[string]string{"publish_id": id}, &response)
	if err != nil {
		return OfficialPublishResult{}, err
	}
	if response.Status == nil {
		return OfficialPublishResult{}, errors.New("微信未返回发布状态")
	}
	response.OfficialPublishResult.Status = *response.Status
	return response.OfficialPublishResult, nil
}

// FetchOfficialVideo follows only known WeChat media hosts. The caller obtains the URL from get_material.
func (c *Client) FetchOfficialVideo(ctx context.Context, location string) ([]byte, string, error) {
	u, err := url.Parse(location)
	if err != nil || !trustedVideoURL(u) {
		return nil, "", errors.New("微信返回的视频地址不可用")
	}
	u.Scheme = "https"
	hc := *c.hc
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 4 || req.URL.Scheme != "https" || !trustedVideoURL(req.URL) {
			return errors.New("微信视频重定向不可用")
		}
		return nil
	}
	return c.officialMedia(ctx, &hc, http.MethodGet, u.String(), nil)
}

func trustedVideoURL(u *url.URL) bool {
	if u == nil || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "weixin.qq.com" || strings.HasSuffix(host, ".weixin.qq.com") || strings.HasSuffix(host, ".qpic.cn") || strings.HasSuffix(host, ".video.qq.com")
}

func (c *Client) officialMedia(ctx context.Context, hc *http.Client, method, endpoint string, body io.Reader) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, "", errors.New("构造微信素材请求失败")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := hc.Do(req)
	if err != nil {
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, "", fmt.Errorf("读取微信素材失败: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // 只读上游响应
	if code := resp.StatusCode; code != http.StatusOK {
		if code >= 400 && code < 500 && code != http.StatusRequestTimeout && code != http.StatusTooManyRequests {
			return nil, "", fmt.Errorf("读取微信素材: HTTP %d: %w", code, ErrInvalidMaterial)
		}
		return nil, "", fmt.Errorf("读取微信素材: HTTP %d", code)
	}
	const limit = 10 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if len(raw) > limit {
		return nil, "", fmt.Errorf("微信素材响应超出大小限制: %w", ErrInvalidMaterial)
	}
	if err != nil {
		return nil, "", errors.New("微信素材响应不完整")
	}
	if b := bytes.TrimSpace(raw); len(b) > 0 && b[0] == '{' {
		var wxErr struct {
			Code    int    `json:"errcode"`
			Message string `json:"errmsg"`
		}
		if json.Unmarshal(b, &wxErr) == nil && wxErr.Code != 0 {
			return nil, "", &APIError{ErrCode: wxErr.Code, ErrMsg: wxErr.Message}
		}
	}
	return raw, resp.Header.Get("Content-Type"), nil
}
