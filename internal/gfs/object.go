package gfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var ErrObjectUnavailable = errors.New("文件服务暂时无法上传或读取图片，请稍后重试")

// UploadObject saves bytes using the same signed multipart protocol as a browser upload.
func (c *Client) UploadObject(ctx context.Context, savePath, name string, data []byte) (int64, error) {
	p := c.UploadPolicy(savePath).PolicyData
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	fields := map[string]string{
		"appId": p.AppID, "policy": p.Policy, "signature": p.Signature, "nonce": p.Nonce,
		"timestamp": strconv.FormatInt(p.Timestamp, 10), "expire": strconv.Itoa(p.Expire),
	}
	for key, value := range fields {
		if err := form.WriteField(key, value); err != nil {
			return 0, err
		}
	}
	file, err := form.CreateFormFile("file", name)
	if err != nil {
		return 0, err
	}
	if _, err := file.Write(data); err != nil {
		return 0, err
	}
	if err := form.Close(); err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.URL+"/v1/upload", &body)
	if err != nil {
		return 0, ErrObjectUnavailable
	}
	req.Header.Set("Content-Type", form.FormDataContentType())
	client := *c.http
	client.Timeout = 30 * time.Second
	resp, err := client.Do(req)
	if err != nil {
		return 0, ErrObjectUnavailable
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response
	var reply struct {
		Code *int `json:"code"`
		Data struct {
			ID json.Number `json:"val"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&reply) != nil ||
		reply.Code == nil || *reply.Code != 0 {
		return 0, ErrObjectUnavailable
	}
	id, err := reply.Data.ID.Int64()
	if err != nil || id <= 0 {
		return 0, ErrObjectUnavailable
	}
	return id, nil
}

// ReadObject resolves and reads the signed object address on the server side.
func (c *Client) ReadObject(ctx context.Context, fileID, maxBytes int64) ([]byte, error) {
	return c.ReadChecked(ctx, fileID, "", false, maxBytes)
}

func (c *Client) ReadChecked(ctx context.Context, fileID int64, dir string, internal bool, maxBytes int64) ([]byte, error) {
	address, err := c.CheckedURL(ctx, fileID, dir, internal)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, ErrObjectUnavailable
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, ErrObjectUnavailable
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxBytes || strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		return nil, ErrObjectUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || len(data) == 0 || int64(len(data)) > maxBytes {
		return nil, ErrObjectUnavailable
	}
	return data, nil
}

// ResolveURL asks GFS to sign the final object URL for the intended reader.
func (c *Client) ResolveURL(ctx context.Context, fileID int64, internal bool) (string, error) {
	var address struct {
		Value string `json:"val"`
	}
	if err := c.get(ctx, c.readURL("/v2/read/url/", fileID, time.Now().Unix(), readExpire, internal), "", &address); err != nil {
		if errors.Is(err, ErrInvalidObject) {
			return "", errMissing
		}
		return "", ErrObjectUnavailable
	}
	object, err := url.Parse(address.Value)
	if err != nil || object.Host == "" || object.User != nil {
		return "", ErrObjectUnavailable
	}
	if object.Scheme != "https" {
		origin, err := url.Parse(c.config.URL)
		if err != nil || object.Scheme != "http" || origin.Scheme != "http" || object.Host != origin.Host {
			return "", ErrObjectUnavailable
		}
	}
	return object.String(), nil
}

var errMissing = errors.New("GFS 对象不存在或不属于当前应用")

var internalOSS = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]\.oss-[a-z0-9-]+-internal\.aliyuncs\.com$`)

// CheckedURL resolves the final URL once and enforces the business directory
// and the expected OSS network before server-side processing.
func (c *Client) CheckedURL(ctx context.Context, fileID int64, dir string, internal bool) (string, error) {
	address, err := c.ResolveURL(ctx, fileID, internal)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(address)
	if err != nil || strings.HasSuffix(strings.ToLower(u.Hostname()), "-internal.aliyuncs.com") != internal ||
		internal && (u.Scheme != "https" || !internalOSS.MatchString(u.Host)) {
		return "", ErrObjectUnavailable
	}
	if dir != "" && (path.Clean(u.Path) != u.Path || path.Dir(u.Path) != "/"+dir) {
		return "", ErrInvalidObject
	}
	return address, nil
}

// DeleteObject 校验所属目录并要求 SDK 验桶。查不到时仍要向 SDK 确认，
// 读接口的 10007 也可能表示应用已换桶，不能单凭它判为清理成功。
func (c *Client) DeleteObject(ctx context.Context, id int64, dir string) error {
	if id <= 0 || dir == "" {
		return ErrInvalidObject
	}
	_, err := c.CheckedURL(ctx, id, dir, true)
	if err != nil && !errors.Is(err, errMissing) {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.URL+"/alioss/sdk/objects/delete", strings.NewReader(`{"ids":[`+strconv.FormatInt(id, 10)+`]}`))
	if err != nil {
		return ErrObjectUnavailable
	}
	req.Header.Set("AccessToken", c.accessToken())
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return ErrObjectUnavailable
	}
	defer resp.Body.Close() //nolint:errcheck // read-only response
	var reply struct {
		Code *int `json:"code"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&reply) != nil || reply.Code == nil || *reply.Code != 0 || !c.absent(ctx, id) {
		return ErrObjectUnavailable
	}
	return nil
}

func (c *Client) absent(ctx context.Context, id int64) bool {
	endpoint := c.config.URL + "/alioss/objects/" + strconv.FormatInt(id, 10) + "/metadata"
	return errors.Is(c.get(ctx, endpoint, c.accessToken(), &Metadata{}), ErrInvalidObject)
}
