// Package gfs implements Go File Server's upload and read signing protocol.
package gfs

import (
	"context"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // GFS compatibility protocol
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	uploadExpire      = 60
	readExpire        = 86400
	maxSiteImageBytes = 512 * 1024
)

var (
	ErrNotConfigured    = errors.New("请先完成系统设置中的 GFS 配置")
	ErrInvalidIcon      = errors.New("请选择通过本次上传提交的 PNG 图标，大小不超过 512 KB")
	ErrInvalidQRCode    = errors.New("请选择通过本次上传提交的 PNG 或 JPEG 二维码，大小不超过 512 KB")
	ErrInvalidSiteImage = errors.New("请检查图片用途和格式，大小不能超过 512 KB")
	ErrUnavailable      = errors.New("GFS 暂时无法读取图片，请稍后重试")
)

type Config struct {
	URL              string
	AppID            string
	AppSecret        string
	PublicReadSecret string
}

type Client struct {
	config Config
	http   *http.Client
}

func New(cfg Config) (*Client, error) {
	if cfg.URL == "" || cfg.AppID == "" || cfg.AppSecret == "" || cfg.PublicReadSecret == "" {
		return nil, ErrNotConfigured
	}
	return &Client{config: cfg, http: &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// Origin identifies the configured GFS instance and application independent of secret rotation.
func (c *Client) Origin() string {
	digest := sha256.Sum256([]byte(c.config.URL + "\x00" + c.config.AppID))
	return hex.EncodeToString(digest[:])
}

type PolicyData struct {
	AppID     string `json:"appId"`
	Policy    string `json:"policy"`
	Signature string `json:"signature"`
	Timestamp int64  `json:"timestamp"`
	Expire    int    `json:"expire"`
	Nonce     string `json:"nonce"`
}

type UploadResponse struct {
	GFSHost    string     `json:"gfsHost"`
	PolicyData PolicyData `json:"policyData"`
}

// 签发上传策略和绑定文件共用相同的目录和格式限制。
func siteImageDir(purpose, ext string) string {
	if ext != ".png" && ext != ".jpg" && (purpose != "case_screenshot" || ext != ".webp") {
		return ""
	}
	switch purpose {
	case "icon":
		if ext == ".png" {
			return "wxcp-site-icons"
		}
	case "wechat_qrcode":
		return "wxcp-site-wechat"
	case "police_icon":
		return "wxcp-site-police"
	case "case_screenshot":
		return "wxcp-site-case-screenshots"
	case "case_qrcode":
		return "wxcp-site-case-qrcode"
	}
	return ""
}

func (c *Client) SiteUploadPolicy(purpose, ticket, format string) (UploadResponse, error) {
	ext := map[string]string{"png": ".png", "jpeg": ".jpg", "webp": ".webp"}[format]
	dir := siteImageDir(purpose, ext)
	if dir == "" {
		return UploadResponse{}, ErrInvalidSiteImage
	}
	return c.UploadPolicy(dir + "/" + ticket + "/{{uuid}}" + ext), nil
}

// UploadPolicy signs a server-selected GFS object path template for browser upload.
func (c *Client) UploadPolicy(savePath string) UploadResponse {
	raw, _ := json.Marshal(struct {
		SavePath        string `json:"savePath"`
		DownloadTimeout int    `json:"downloadTimeout"`
	}{SavePath: savePath}) // fixed JSON fields
	p := PolicyData{
		AppID: c.config.AppID, Policy: base64.StdEncoding.EncodeToString(raw),
		Timestamp: time.Now().Unix(), Expire: uploadExpire, Nonce: rand.Text()[:6],
	}
	p.Signature = md5Hex(fmt.Sprintf("%s_%s_%d_%d_%s_%s", p.AppID, p.Policy, p.Timestamp, p.Expire, p.Nonce, md5Hex(c.config.AppSecret)))
	return UploadResponse{GFSHost: c.config.URL, PolicyData: p}
}

func (c *Client) ReadURL(fileID int64) string { return c.readURL("/read/", fileID, readExpire, false) }

func (c *Client) readURL(path string, fileID int64, expire int, internal bool) string {
	flag := 0
	if internal {
		flag = 1
	}
	// This is the GFS read policy's fixed JSON shape. The server signs the base64 bytes as received.
	raw := fmt.Sprintf(`{"userId":"0","fileId":%d,"imageWidth":0,"imageHeight":0,"internalFlag":%d}`, fileID, flag)
	policy := base64.StdEncoding.EncodeToString([]byte(raw))
	ts := time.Now().Unix()
	secret := c.config.PublicReadSecret
	signature := md5Hex(fmt.Sprintf("%s_%s_%d_%d_%s", secret, policy, ts, expire, secret))
	return fmt.Sprintf("%s%s%s?timestamp=%d&expire=%d&signature=%s", c.config.URL, path, policy, ts, expire, signature)
}

// ValidateSiteImage 核对实际对象路径和图片元信息，不能只依赖浏览器传入的文件 ID。
func (c *Client) ValidateSiteImage(ctx context.Context, fileID int64, ticket, purpose string) error {
	err := c.validateSiteImage(ctx, fileID, ticket, purpose)
	if !errors.Is(err, ErrInvalidIcon) {
		return err
	}
	switch purpose {
	case "icon":
		return ErrInvalidIcon
	case "wechat_qrcode", "case_qrcode":
		return ErrInvalidQRCode
	default:
		return ErrInvalidSiteImage
	}
}

func (c *Client) validateSiteImage(ctx context.Context, fileID int64, ticket, purpose string) error {
	var address struct {
		Value string `json:"val"`
	}
	if err := c.get(ctx, c.readURL("/read/url/", fileID, uploadExpire, false), "", &address); err != nil {
		return err
	}
	u, err := url.Parse(address.Value)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ErrInvalidIcon
	}
	ext := path.Ext(u.Path)
	dir := siteImageDir(purpose, ext)
	key, found := strings.CutPrefix(u.Path, "/"+dir+"/"+ticket+"/")
	if dir == "" || !found || len(key) <= len(ext) || strings.Contains(key, "/") {
		return ErrInvalidIcon
	}
	format := strings.TrimPrefix(ext, ".")
	if format == "jpg" {
		format = "jpeg"
	}
	var image struct {
		FileID      int64  `json:"fileId"`
		Size        int64  `json:"fileSize"`
		ContentType string `json:"contentType"`
		Image       struct {
			Format string `json:"format"`
		} `json:"imageMetadata"`
	}
	endpoint := fmt.Sprintf("%s/alioss/objects/%d/metadata", c.config.URL, fileID)
	if err := c.get(ctx, endpoint, c.accessToken(), &image); err != nil {
		return err
	}
	// OSS 对 JPEG 返回的格式名可能是 jpg，MIME 仍须为 image/jpeg。
	if strings.EqualFold(image.Image.Format, "jpg") {
		image.Image.Format = "jpeg"
	}
	if image.FileID != fileID || image.Size <= 0 || image.Size > maxSiteImageBytes || image.ContentType != "image/"+format || !strings.EqualFold(image.Image.Format, format) {
		return ErrInvalidIcon
	}
	return nil
}

func (c *Client) get(ctx context.Context, endpoint, accessToken string, data any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ErrUnavailable
	}
	if accessToken != "" {
		req.Header.Set("AccessToken", accessToken)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return ErrUnavailable // exclude signed URLs from errors and logs
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response
	var body struct {
		Code *int `json:"code"`
		Data any  `json:"data"`
	}
	body.Data = data
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&body) != nil || body.Code == nil {
		return ErrUnavailable
	}
	if *body.Code == 10007 {
		return ErrInvalidIcon
	}
	if *body.Code != 0 {
		return ErrUnavailable
	}
	return nil
}

func (c *Client) accessToken() string {
	id := c.config.AppID
	expiry := strconv.FormatInt(time.Now().Unix()+60, 10)
	mac := hmac.New(sha256.New, []byte(md5Hex(c.config.AppSecret)))
	_, _ = io.WriteString(mac, id+expiry)
	b64 := base64.RawURLEncoding
	return b64.EncodeToString([]byte(id)) + "." + b64.EncodeToString([]byte(expiry)) + "." + b64.EncodeToString(mac.Sum(nil))
}

func md5Hex(s string) string {
	digest := md5.Sum([]byte(s)) //nolint:gosec // GFS compatibility protocol
	return hex.EncodeToString(digest[:])
}
