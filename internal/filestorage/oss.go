package filestorage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/credentials"
)

const ossFormTTL = time.Minute

type ossStore struct {
	cfg            Config
	public, server *oss.Client
}

// Share the transport across configuration reloads. Never forward a signed request.
var ossHTTP = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func newOSS(c Config) *ossStore {
	base := oss.NewConfig().WithRegion(c.Region).
		WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.AccessKeyID, c.Secret)).
		WithHttpClient(ossHTTP)
	if c.Domain != "" {
		base.WithEndpoint(c.Domain).WithUseCName(true)
	}
	o := &ossStore{cfg: c, public: oss.NewClient(base)}
	o.server = o.public
	if c.Internal {
		intranet := *base
		intranet.Endpoint = nil
		o.server = oss.NewClient(intranet.WithUseCName(false).WithUseInternalEndpoint(true))
	}
	return o
}

// PostObject uses the V4 form policy, not the SDK's presigned PUT protocol.
func (o *ossStore) form(key string, req Request) Form {
	now := time.Now().UTC()
	date := now.Format("20060102")
	expires := now.Add(ossFormTTL)
	c := o.cfg
	fields := map[string]string{
		"key":                     key,
		"x-oss-forbid-overwrite":  "true",
		"x-oss-signature-version": "OSS4-HMAC-SHA256",
		"x-oss-date":              now.Format("20060102T150405Z"),
		"x-oss-credential":        c.AccessKeyID + "/" + date + "/" + c.Region + "/oss/aliyun_v4_request",
		"content-type":            req.ContentType,
	}
	conditions := []any{map[string]string{"bucket": c.Bucket}, []any{"content-length-range", req.Size, req.Size}}
	for k, v := range fields {
		conditions = append(conditions, map[string]string{k: v})
	}
	raw, _ := json.Marshal(map[string]any{"expiration": expires.Format(time.RFC3339), "conditions": conditions}) // scalar types only
	fields["policy"] = base64.StdEncoding.EncodeToString(raw)
	sig := []byte("aliyun_v4" + c.Secret)
	for _, part := range []string{date, c.Region, "oss", "aliyun_v4_request", fields["policy"]} {
		h := hmac.New(sha256.New, sig)
		h.Write([]byte(part))
		sig = h.Sum(nil)
	}
	fields["x-oss-signature"] = hex.EncodeToString(sig)
	endpoint := c.Domain
	if endpoint == "" {
		endpoint = "https://" + c.Bucket + ".oss-" + c.Region + ".aliyuncs.com"
	}
	return Form{URL: endpoint, Fields: fields, ExpiresAt: expires.Unix()}
}

func (o *ossStore) verify(ctx context.Context, key, target string, req Request) error {
	if key != target {
		return ErrInvalid
	}
	meta, err := o.server.HeadObject(ctx, &oss.HeadObjectRequest{Bucket: &o.cfg.Bucket, Key: &key})
	if err != nil {
		return ErrUnavailable
	}
	// OSS ignores x-oss-forbid-overwrite for versioned objects. A browser
	// could reuse the form to change a confirmed object before expiry.
	if oss.ToString(meta.VersionId) != "" {
		return fmt.Errorf("%w，OSS 直传防覆盖需要未开启版本控制的 Bucket", ErrInvalid)
	}
	if meta.ContentLength != req.Size || oss.ToString(meta.ContentType) != req.ContentType {
		return ErrInvalid
	}
	if req.ContentType == "video/mp4" {
		if !o.cfg.Internal {
			return ErrUnavailable
		}
		addr, err := o.address(ctx, key, path.Dir(key), WeChat)
		if err != nil {
			return err
		}
		return verifyVideo(ctx, addr)
	}
	info, err := o.server.GetObject(ctx, &oss.GetObjectRequest{Bucket: &o.cfg.Bucket, Key: &key, Process: oss.Ptr("image/info")})
	if err != nil {
		return ErrUnavailable
	}
	defer info.Body.Close() //nolint:errcheck // read-only response
	var image struct {
		Format                  struct{ Value string }
		ImageWidth, ImageHeight struct{ Value json.Number }
	}
	if err = json.NewDecoder(io.LimitReader(info.Body, 64<<10)).Decode(&image); err != nil {
		return ErrInvalid
	}
	return verifyImage(req, meta.ContentLength, oss.ToString(meta.ContentType), image.Format.Value, image.ImageWidth.Value, image.ImageHeight.Value)
}

func (o *ossStore) save(ctx context.Context, key, _ string, data []byte) (string, error) {
	_, err := o.server.PutObject(ctx, &oss.PutObjectRequest{Bucket: &o.cfg.Bucket, Key: &key, Body: bytes.NewReader(data), ContentType: oss.Ptr(contentType(data)), ForbidOverwrite: oss.Ptr("true")})
	if err != nil {
		return "", ErrUnavailable
	}
	return key, nil
}

func (o *ossStore) address(ctx context.Context, key, dir string, use ReadUse) (string, error) {
	if !matchesDir(key, dir) {
		return "", ErrInvalid
	}
	client := o.public
	if use == WeChat {
		client = o.server
	}
	out, err := client.Presign(ctx, &oss.GetObjectRequest{Bucket: &o.cfg.Bucket, Key: &key}, oss.PresignExpires(readTTL))
	if err != nil {
		return "", ErrUnavailable
	}
	return out.URL, nil
}

// Prefix edits apply to new uploads only. Match complete directory components.
func matchesDir(key, dir string) bool {
	return dir == "" || (strings.HasSuffix("/"+path.Dir(key), "/"+dir) && path.Clean(key) == key)
}

func (o *ossStore) read(ctx context.Context, key, dir string, maxBytes int64, internal bool) ([]byte, error) {
	if !matchesDir(key, dir) {
		return nil, ErrInvalid
	}
	if internal && !o.cfg.Internal {
		return nil, ErrUnavailable
	}
	result, err := o.server.GetObject(ctx, &oss.GetObjectRequest{Bucket: &o.cfg.Bucket, Key: &key})
	if err != nil {
		return nil, ErrUnavailable
	}
	defer result.Body.Close() //nolint:errcheck // read-only response
	if result.ContentLength > maxBytes {
		return nil, ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(result.Body, maxBytes+1))
	if err != nil || len(data) == 0 || int64(len(data)) > maxBytes {
		return nil, ErrUnavailable
	}
	return data, nil
}

func (o *ossStore) delete(ctx context.Context, key, dir string) error {
	if !matchesDir(key, dir) {
		return ErrInvalid
	}
	// 自定义浏览器域名可能经过 CDN，清理和复查直连原桶。
	client := o.server
	if !o.cfg.Internal && o.cfg.Domain != "" {
		c := o.cfg
		c.Domain = ""
		client = newOSS(c).server
	}
	out, err := client.DeleteObject(ctx, &oss.DeleteObjectRequest{Bucket: &o.cfg.Bucket, Key: &key})
	if err != nil || out.DeleteMarker || oss.ToString(out.VersionId) != "" {
		return ErrUnavailable
	}
	exists, err := client.IsObjectExist(ctx, o.cfg.Bucket, key)
	if err != nil || exists {
		return ErrUnavailable
	}
	return nil
}
