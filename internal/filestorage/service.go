package filestorage

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf8"
)

type upload struct {
	Owner, Dir, Origin, Target string
	Test                       bool
	Request                    Request
	Key                        string
	ID                         int64
}

func ticketKey(ticket string) string { return "wxcp:filestorage:upload:" + ticket }

func (s *Service) Prepare(ctx context.Context, scope Scope, req Request) (Form, error) {
	format, ok := strings.CutPrefix(req.ContentType, "image/")
	if req.ContentType == "video/mp4" {
		format, ok = "mp4", slices.Contains(scope.Formats, "video/mp4")
	} else {
		ok = ok && !strings.Contains(format, "/") && slices.Contains(scope.Formats, format)
	}
	if !ok || scope.Owner == "" || !validDir(scope.Dir) || req.Size <= 0 || req.Size > scope.MaxBytes || strings.TrimSpace(req.Name) == "" || utf8.RuneCountInString(req.Name) > 255 {
		return Form{}, fmt.Errorf("%w，请检查文件名、格式和大小", ErrInvalid)
	}
	if format == "jpeg" {
		format = "jpg"
	}
	ticket := rand.Text()
	target := s.cfg.Prefix + scope.Dir + "/" + ticket + "." + format
	if len(target) > 1024 {
		return Form{}, ErrInvalid
	}
	f := s.store.form(target, req)
	f.Provider, f.Ticket = s.cfg.Provider, ticket
	t := upload{Owner: scope.Owner, Dir: scope.Dir, Origin: s.Origin(), Target: target, Test: s.test, Request: req}
	raw, err := json.Marshal(t)
	if err != nil {
		return Form{}, err
	}
	if err = s.repo.mc.Set(ctx, ticketKey(ticket), string(raw), ticketTTL); err != nil {
		return Form{}, err
	}
	return f, nil
}

func (s *Service) ticket(ctx context.Context, scope Scope, ticket string) (upload, string, error) {
	var t upload
	raw, found, err := s.repo.mc.Get(ctx, ticketKey(ticket))
	if err != nil {
		return t, "", err
	}
	if !found || json.Unmarshal([]byte(raw), &t) != nil || t.Test != s.test || scope.Owner != t.Owner || scope.Dir != t.Dir {
		return t, "", fmt.Errorf("%w，上传凭证已失效，请重新上传", ErrInvalid)
	}
	if t.Origin != s.Origin() {
		return t, "", ErrOrigin
	}
	return t, raw, nil
}

// Confirm pins a verified object before registering it, so retries cannot swap a
// GFS object even if two uploads used the same still-valid form.
func (s *Service) Confirm(ctx context.Context, scope Scope, rec Receipt) (File, error) {
	t, raw, err := s.ticket(ctx, scope, rec.Ticket)
	if err != nil {
		return File{}, err
	}
	if rec.Key == "" || t.Key != "" && rec.Key != t.Key || t.Request.Size > scope.MaxBytes || !slices.Contains(scope.Formats, strings.TrimPrefix(t.Request.ContentType, "image/")) {
		return File{}, ErrInvalid
	}
	file := File{ID: t.ID, Key: rec.Key, Name: t.Request.Name, ContentType: t.Request.ContentType, Size: t.Request.Size}
	update := func() error {
		next, err := json.Marshal(t)
		if err != nil {
			return err
		}
		changed, err := s.repo.mc.CompareAndSwap(ctx, ticketKey(rec.Ticket), raw, string(next))
		if err != nil {
			return err
		}
		if changed {
			raw = string(next)
			return nil
		}
		// Another request advanced the ticket. Only the same object can reuse its result.
		t, raw, err = s.ticket(ctx, scope, rec.Ticket)
		if err != nil {
			return err
		}
		if t.Key != rec.Key {
			return ErrInvalid
		}
		return nil
	}
	if t.Key == "" {
		if err = s.store.verify(ctx, rec.Key, t.Target, t.Request); err != nil {
			return File{}, err
		}
		t.Key = rec.Key
		if err = update(); err != nil {
			return File{}, err
		}
	}
	if t.ID > 0 {
		file.ID = t.ID
		return file, nil
	}
	if s.test {
		file.URL, err = s.store.address(ctx, rec.Key, "", Preview)
		return file, err
	}
	if scope.PrivateName {
		file.Name = ""
	}
	file, err = s.repo.register(ctx, s.cfg.Provider, t.Origin, file)
	file.Name = t.Request.Name
	if err != nil {
		return File{}, err
	}
	t.ID = file.ID
	if err = update(); err != nil {
		return File{}, err
	}
	file.ID = t.ID
	return file, nil
}

func (s *Service) Bound(ctx context.Context, scope Scope, ticket string, id int64) bool {
	t, _, err := s.ticket(ctx, scope, ticket)
	return err == nil && id > 0 && id == t.ID
}

func (s *Service) Save(ctx context.Context, dir, name string, data []byte) (File, error) {
	if s.test || !validDir(dir) || len(data) == 0 {
		return File{}, ErrInvalid
	}
	key := s.cfg.Prefix + dir + "/" + rand.Text() + strings.ToLower(path.Ext(name))
	if len(key) > 1024 {
		return File{}, ErrInvalid
	}
	key, err := s.store.save(ctx, key, name, data)
	if err != nil {
		return File{}, err
	}
	return s.repo.register(ctx, s.cfg.Provider, s.Origin(), File{Key: key, Name: name, ContentType: contentType(data), Size: int64(len(data))})
}

func (s *Service) URL(ctx context.Context, id int64, dir string, use ReadUse) (string, error) {
	key, err := s.lookup(ctx, id)
	if err != nil {
		return "", err
	}
	return s.store.address(ctx, key, dir, use)
}

// BrowserURLs resolves a single authorized object once for both the img tag and fetch.
func (s *Service) BrowserURLs(ctx context.Context, id int64, dir string) (string, string, error) {
	key, err := s.lookup(ctx, id)
	if err != nil {
		return "", "", err
	}
	direct, err := s.store.address(ctx, key, dir, Fetch)
	if err != nil {
		return "", "", err
	}
	if s.cfg.Provider == "oss" {
		return direct, direct, nil
	}
	preview, err := s.store.address(ctx, key, "", Preview)
	return preview, direct, err
}

// Read is only for operations that need the bytes (MCP and image processing).
func (s *Service) Read(ctx context.Context, id int64, dir string, maxBytes int64) ([]byte, error) {
	key, err := s.lookup(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.store.read(ctx, key, dir, maxBytes, s.cfg.Internal)
}

func (s *Service) TestInternal(ctx context.Context, file File) error {
	if !s.test || file.Key == "" {
		return ErrInvalid
	}
	_, err := s.store.read(ctx, file.Key, "", file.Size, true)
	return err
}

// ReadForWeChat 强制内网，仅供有明确大小上限的原件使用。
func (s *Service) ReadForWeChat(ctx context.Context, id int64, dir string, maxBytes int64) ([]byte, error) {
	if !validDir(dir) || maxBytes <= 0 {
		return nil, ErrInvalid
	}
	key, err := s.lookup(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.store.read(ctx, key, dir, maxBytes, true)
}

func (s *Service) Delete(ctx context.Context, id int64, dir string) error {
	if !validDir(dir) || s.test {
		return ErrInvalid
	}
	key, err := s.lookup(ctx, id)
	if err != nil {
		return err
	}
	if s.cfg.Provider == "oss" {
		// 防覆盖只在对象存在时生效。确认入库晚于签发，从入库起保留一个
		// 表单有效期再清理，避免旧表单重新写入相同的对象键。
		var age int64
		if err = s.repo.db.QueryRowContext(ctx, "SELECT TIMESTAMPDIFF(MICROSECOND,created_at,NOW(6)) FROM storage_file WHERE id=?", id).Scan(&age); err != nil {
			return err
		}
		if age < ossFormTTL.Microseconds() {
			return ErrUploadActive
		}
	}
	return s.store.delete(ctx, key, dir)
}

// OpenForWeChat 对大文件校验已确认的实际长度，不将整段视频载入内存。
func (s *Service) OpenForWeChat(ctx context.Context, id int64, dir string, size int64) (io.ReadCloser, error) {
	if !validDir(dir) || size <= 0 {
		return nil, ErrInvalid
	}
	if s.cfg.Provider == "oss" && !s.cfg.Internal {
		return nil, ErrUnavailable
	}
	addr, err := s.URL(ctx, id, dir, WeChat)
	if err != nil {
		return nil, err
	}
	resp, err := internalGet(ctx, addr, false)
	if err != nil {
		return nil, err
	}
	if resp.ContentLength != size || strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		_ = resp.Body.Close() // read-only response
		return nil, ErrUnavailable
	}
	return resp.Body, nil
}
