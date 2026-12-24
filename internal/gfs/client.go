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
	"time"
)

const (
	uploadExpire = 60
	readExpire   = 300
)

var (
	ErrNotConfigured = errors.New("请先在文件存储中配置 GFS")
	ErrInvalidObject = errors.New("GFS 文件无效")
	ErrUnavailable   = errors.New("GFS 暂时无法读取图片，请稍后重试")
)

type Config struct {
	URL       string
	AppID     string
	AppSecret string
}

type Client struct {
	config Config
	http   *http.Client
}

func New(cfg Config) (*Client, error) {
	if cfg.URL == "" || cfg.AppID == "" || cfg.AppSecret == "" {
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

func (c *Client) ReadURL(fileID int64) string {
	return c.readURL("/v2/read/", fileID, time.Now().Unix(), readExpire, false)
}

// Both V2 endpoints sign the exact unpadded policy used in the path.
func (c *Client) readURL(route string, fileID, timestamp int64, expire int, internal bool) string {
	raw := fmt.Sprintf(`{"fileId":%d}`, fileID)
	if internal {
		raw = fmt.Sprintf(`{"fileId":%d,"internalFlag":1}`, fileID)
	}
	policy := base64.RawURLEncoding.EncodeToString([]byte(raw))
	mac := hmac.New(sha256.New, []byte(md5Hex(c.config.AppSecret)))
	_, _ = fmt.Fprintf(mac, "%s_%s_%d_%d", c.config.AppID, policy, timestamp, expire) // hash.Hash.Write never returns an error
	return fmt.Sprintf("%s%s%s?appId=%s&timestamp=%d&expire=%d&signature=%x", c.config.URL, route, policy, url.QueryEscape(c.config.AppID), timestamp, expire, mac.Sum(nil))
}

type Metadata struct {
	FileID      int64  `json:"fileId"`
	Size        int64  `json:"fileSize"`
	ContentType string `json:"contentType"`
	Image       struct {
		Format string      `json:"format"`
		Width  json.Number `json:"imageWidth"`
		Height json.Number `json:"imageHeight"`
	} `json:"imageMetadata"`
}

func (c *Client) Metadata(ctx context.Context, fileID int64) (Metadata, error) {
	var m Metadata
	endpoint := fmt.Sprintf("%s/alioss/objects/%d/metadata", c.config.URL, fileID)
	if err := c.get(ctx, endpoint, c.accessToken(), &m); err != nil {
		return m, err
	}
	if m.FileID != fileID {
		return m, ErrInvalidObject
	}
	return m, nil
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
		return ErrInvalidObject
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
