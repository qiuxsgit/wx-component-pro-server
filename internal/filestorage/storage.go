// Package filestorage owns platform file IDs and direct upload authorizations.
package filestorage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	ticketTTL = 15 * time.Minute
	readTTL   = 5 * time.Minute
)

var (
	ErrNotConfigured = errors.New("请先在平台设置的文件存储中配置存储服务")
	ErrOrigin        = errors.New("文件所属存储已变更")
	ErrInvalid       = errors.New("文件或存储配置无效")
	ErrUnavailable   = errors.New("文件存储服务暂时不可用")
)

type Config struct {
	Provider    string `json:"provider"`
	URL         string `json:"url,omitempty"`
	AppID       string `json:"app_id,omitempty"`
	Region      string `json:"region,omitempty"`
	Bucket      string `json:"bucket,omitempty"`
	AccessKeyID string `json:"access_key_id,omitempty"`
	Domain      string `json:"domain,omitempty"`
	Prefix      string `json:"prefix,omitempty"`
	Internal    bool   `json:"internal"`
	Secret      string `json:"secret,omitempty"`
	Configured  bool   `json:"configured"`
}

// Origin deliberately excludes rotating credentials and new-upload prefixes.
func (c Config) Origin() string {
	identity := c.URL + "\x00" + c.AppID
	if c.Provider == "oss" {
		identity = c.Region + "\x00" + c.Bucket
	}
	h := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(h[:])
}

type Request struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

type Receipt struct {
	Ticket string `json:"ticket"`
	Key    string `json:"key"`
}

type File struct {
	ID          int64  `json:"id,string"`
	Key         string `json:"-"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	URL         string `json:"url,omitempty"`
}

type Scope struct {
	Owner, Dir string
	MaxBytes   int64
	Formats    []string
}

type Form struct {
	URL       string            `json:"url"`
	Ticket    string            `json:"ticket"`
	Provider  string            `json:"provider"`
	Fields    map[string]string `json:"fields"`
	ExpiresAt int64             `json:"expires_at"`
}

// ReadUse distinguishes ordinary display, browser byte access and server-side WeChat processing.
type ReadUse string

const (
	Preview ReadUse = "preview"
	Fetch   ReadUse = "fetch"
	WeChat  ReadUse = "wechat"
)

type adapter interface {
	form(key string, req Request) Form
	verify(ctx context.Context, key, target string, req Request) error
	save(ctx context.Context, key, name string, data []byte) (string, error)
	read(ctx context.Context, key, dir string, maxBytes int64, internal bool) ([]byte, error)
	address(ctx context.Context, key, dir string, use ReadUse) (string, error)
}

type Service struct {
	repo  *Repository
	cfg   Config
	store adapter
	test  bool
}

func (s *Service) Origin() string { return s.cfg.Origin() }

func verifyImage(req Request, size int64, mime, format string, width, height json.Number) error {
	format = strings.ToLower(format)
	if format == "jpg" {
		format = "jpeg"
	}
	w, err := width.Int64()
	if err != nil || w <= 0 {
		return ErrInvalid
	}
	h, err := height.Int64()
	if err != nil || h <= 0 || w > 40_000_000/h || size != req.Size || mime != req.ContentType || "image/"+format != mime {
		return ErrInvalid
	}
	return nil
}

func contentType(data []byte) string { return http.DetectContentType(data) }
