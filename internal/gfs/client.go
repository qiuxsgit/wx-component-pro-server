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
	"strconv"
	"strings"
	"time"
)

const (
	uploadExpire      = 60
	readExpire        = 86400
	iconDir           = "wxcp-site-icons/"
	wechatDir         = "wxcp-site-wechat/"
	maxSiteImageBytes = 512 * 1024
)

var (
	ErrNotConfigured = errors.New("请先完成系统设置中的 GFS 配置")
	ErrInvalidIcon   = errors.New("请选择通过本次上传提交的 PNG 图标，大小不超过 512 KB")
	ErrInvalidQRCode = errors.New("请选择通过本次上传提交的 PNG 或 JPEG 二维码，大小不超过 512 KB")
	ErrUnavailable   = errors.New("GFS 暂时无法读取图片，请稍后重试")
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

func (c *Client) IconUploadPolicy(ticket string) UploadResponse {
	return c.UploadPolicy(iconDir + ticket + "/{{uuid}}.png")
}

func (c *Client) WechatUploadPolicy(ticket, format string) UploadResponse {
	ext := ".png"
	if format == "jpeg" {
		ext = ".jpg"
	}
	return c.UploadPolicy(wechatDir + ticket + "/{{uuid}}" + ext)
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

func (c *Client) ReadURL(fileID int64) string { return c.readURL("/read/", fileID, readExpire) }

func (c *Client) readURL(path string, fileID int64, expire int) string {
	// This is the GFS read policy's fixed JSON shape. The server signs the base64 bytes as received.
	raw := fmt.Sprintf(`{"userId":"0","fileId":%d,"imageWidth":0,"imageHeight":0,"internalFlag":0}`, fileID)
	policy := base64.StdEncoding.EncodeToString([]byte(raw))
	ts := time.Now().Unix()
	secret := c.config.PublicReadSecret
	signature := md5Hex(fmt.Sprintf("%s_%s_%d_%d_%s", secret, policy, ts, expire, secret))
	return fmt.Sprintf("%s%s%s?timestamp=%d&expire=%d&signature=%s", c.config.URL, path, policy, ts, expire, signature)
}

// ValidateIcon checks the GFS-generated object path and the actual image metadata.
// SDK metadata identifies the file but does not carry its object key. The SDK read
// address exposes the OSS path, which must match the directory from this upload ticket.
func (c *Client) ValidateIcon(ctx context.Context, fileID int64, ticket string) error {
	return c.validateSiteImage(ctx, fileID, iconDir+ticket, false)
}

func (c *Client) ValidateWechatQRCode(ctx context.Context, fileID int64, ticket string) error {
	err := c.validateSiteImage(ctx, fileID, wechatDir+ticket, true)
	if errors.Is(err, ErrInvalidIcon) {
		return ErrInvalidQRCode
	}
	return err
}

func (c *Client) validateSiteImage(ctx context.Context, fileID int64, dir string, allowJPEG bool) error {
	var address struct {
		Value string `json:"val"`
	}
	if err := c.get(ctx, c.readURL("/read/url/", fileID, uploadExpire), "", &address); err != nil {
		return err
	}
	u, err := url.Parse(address.Value)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ErrInvalidIcon
	}
	key, found := strings.CutPrefix(u.Path, "/"+dir+"/")
	format := "png"
	if allowJPEG && strings.HasSuffix(key, ".jpg") {
		format = "jpeg"
	} else if !strings.HasSuffix(key, ".png") {
		return ErrInvalidIcon
	}
	if !found || key == "" || strings.Contains(key, "/") {
		return ErrInvalidIcon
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
