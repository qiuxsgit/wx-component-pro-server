package filestorage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path"
	"regexp"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

type Repository struct {
	db  *sql.DB
	box *secretbox.Box
	ids *idgen.Generator
	mc  cache.Cache
}

func New(db *sql.DB, box *secretbox.Box, ids *idgen.Generator, mc cache.Cache) *Repository {
	return &Repository{db: db, box: box, ids: ids, mc: mc}
}

func (r *Repository) load(ctx context.Context) (Config, string, error) {
	var provider, encrypted string
	var raw []byte
	err := r.db.QueryRowContext(ctx, `SELECT provider, config_json, secret_ciphertext FROM storage_config WHERE id=-1`).Scan(&provider, &raw, &encrypted)
	if err != nil {
		return Config{}, "", err
	}
	if provider == "" {
		return Config{}, "", nil
	}
	var c Config
	if err = json.Unmarshal(raw, &c); err != nil {
		return Config{}, "", err
	}
	c.Provider, c.Secret, c.Configured = provider, "", encrypted != ""
	return c, encrypted, nil
}

func (r *Repository) Config(ctx context.Context) (Config, error) {
	c, _, err := r.load(ctx)
	return c, err
}

var (
	bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	regionPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)+$`)
)

func endpoint(value string, allowLocal bool) bool {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || value != u.Scheme+"://"+u.Host {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if u.Scheme == "http" {
		return allowLocal && (host == "localhost" || net.ParseIP(host).IsLoopback())
	}
	return u.Scheme == "https" && !strings.HasSuffix(host, "-internal.aliyuncs.com") && (allowLocal || net.ParseIP(host) == nil)
}

func (c Config) normalize() (Config, error) {
	c.Configured = false
	if c.Secret != "" && strings.TrimSpace(c.Secret) == "" {
		return Config{}, fmt.Errorf("%w，密钥不可全为空格", ErrInvalid)
	}
	switch c.Provider {
	case "gfs":
		c.URL = strings.TrimRight(strings.TrimSpace(c.URL), "/")
		c.AppID = strings.TrimSpace(c.AppID)
		if !endpoint(c.URL, true) || c.AppID == "" {
			return Config{}, fmt.Errorf("%w，请填写有效的 GFS HTTPS 服务地址和应用 ID", ErrInvalid)
		}
		c.Domain, c.Region, c.Bucket, c.AccessKeyID, c.Prefix, c.Internal = "", "", "", "", "", false
	case "oss":
		c.URL, c.AppID = "", ""
		c.Region = strings.TrimSpace(c.Region)
		c.Bucket = strings.TrimSpace(c.Bucket)
		c.AccessKeyID = strings.TrimSpace(c.AccessKeyID)
		c.Domain = strings.TrimRight(strings.TrimSpace(c.Domain), "/")
		c.Prefix = strings.Trim(strings.TrimSpace(c.Prefix), "/")
		if c.Prefix == "" {
			c.Prefix = "wxcp"
		}
		if !bucketPattern.MatchString(c.Bucket) || !regionPattern.MatchString(c.Region) || strings.HasSuffix(c.Region, "-internal") || c.AccessKeyID == "" {
			return Config{}, fmt.Errorf("%w，请填写有效的 OSS 地域、Bucket 和 AccessKey ID", ErrInvalid)
		}
		if c.Domain != "" && !endpoint(c.Domain, false) {
			return Config{}, fmt.Errorf("%w，自定义域名必须是 HTTPS 根地址", ErrInvalid)
		}
		if !validDir(c.Prefix) || len(c.Prefix) > 768 || strings.Contains(c.Prefix, "${") {
			return Config{}, fmt.Errorf("%w，请检查存储目录前缀", ErrInvalid)
		}
		c.Prefix += "/"
	default:
		return Config{}, ErrInvalid
	}
	return c, nil
}

func validDir(dir string) bool {
	return dir != "" && dir != "." && dir != ".." && !strings.HasPrefix(dir, "/") && !strings.HasPrefix(dir, "../") && path.Clean(dir) == dir && !strings.ContainsAny(dir, "\\\r\n\x00")
}

func (r *Repository) resolve(ctx context.Context, input Config) (Config, error) {
	c, err := input.normalize()
	if err != nil {
		return Config{}, err
	}
	if c.Secret != "" {
		return c, nil
	}
	saved, ciphertext, err := r.load(ctx)
	if err != nil {
		return Config{}, err
	}
	if !saved.Configured || saved.Provider != c.Provider || saved.Origin() != c.Origin() || saved.AccessKeyID != c.AccessKeyID {
		return Config{}, fmt.Errorf("%w，请填写当前存储的密钥", ErrInvalid)
	}
	c.Secret, err = r.box.Open(ciphertext)
	return c, err
}

func (r *Repository) SaveConfig(ctx context.Context, input Config) error {
	c, err := r.resolve(ctx, input)
	if err != nil {
		return err
	}
	cipher, err := r.box.Seal(c.Secret)
	if err != nil {
		return err
	}
	c.Secret = ""
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `UPDATE storage_config SET provider=?, config_json=?, secret_ciphertext=?, updated_at=NOW(6) WHERE id=-1`, c.Provider, raw, cipher)
	return err
}

func (r *Repository) Storage(ctx context.Context) (*Service, error) {
	c, encrypted, err := r.load(ctx)
	if err != nil {
		return nil, err
	}
	if !c.Configured {
		return nil, ErrNotConfigured
	}
	c.Secret, err = r.box.Open(encrypted)
	if err != nil {
		return nil, err
	}
	return r.service(c, false)
}

func (r *Repository) Test(ctx context.Context, input Config) (*Service, error) {
	c, err := r.resolve(ctx, input)
	if err != nil {
		return nil, err
	}
	return r.service(c, true)
}

func (r *Repository) service(c Config, test bool) (*Service, error) {
	s := &Service{repo: r, cfg: c, test: test}
	switch c.Provider {
	case "gfs":
		g, err := newGFS(c)
		if err != nil {
			return nil, err
		}
		s.store = g
	case "oss":
		s.store = newOSS(c)
	default:
		return nil, ErrNotConfigured
	}
	return s, nil
}

// Register imports a GFS reference without touching the object or consuming an ID on retry.
func (r *Repository) Register(ctx context.Context, origin, key, name, contentType string, size int64) (File, error) {
	if _, err := gfsID(key); err != nil || len(origin) != 64 {
		return File{}, ErrInvalid
	}
	return r.register(ctx, "gfs", origin, File{Key: key, Name: name, ContentType: contentType, Size: size})
}

func (r *Repository) register(ctx context.Context, provider, origin string, f File) (File, error) {
	find := func() error {
		return r.db.QueryRowContext(ctx, `SELECT id FROM storage_file WHERE provider=? AND storage_origin=? AND file_key=?`, provider, origin, f.Key).Scan(&f.ID)
	}
	if err := find(); !errors.Is(err, sql.ErrNoRows) {
		return f, err
	}
	err := r.ids.Insert(ctx, "storage_file", func(id int64) error {
		f.ID = id
		_, e := r.db.ExecContext(ctx, `INSERT INTO storage_file
  (id,provider,storage_origin,file_key,file_name,content_type,file_size,created_at)
  VALUES (?,?,?,?,?,?,?,NOW(6))`, id, provider, origin, f.Key, f.Name, f.ContentType, f.Size)
		return e
	})
	if database.IsDuplicateKey(err, "uk_storage_object") {
		err = find()
	}
	return f, err
}

func (s *Service) lookup(ctx context.Context, id int64) (string, error) {
	var key, provider, origin string
	err := s.repo.db.QueryRowContext(ctx, `SELECT provider, storage_origin, file_key FROM storage_file WHERE id=?`, id).Scan(&provider, &origin, &key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUnavailable
	}
	if err != nil {
		return "", err
	}
	if provider != s.cfg.Provider || origin != s.Origin() {
		return "", ErrOrigin
	}
	return key, nil
}
