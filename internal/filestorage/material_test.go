package filestorage

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestMaterialIsolation(t *testing.T) {
	r, m := mockRepo(t)
	ctx := t.Context()
	var target string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if !strings.HasPrefix(q.URL.Path, "/v2/read/url/") {
			t.Error("unexpected GFS call")
			return
		}
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, target)
	}))
	defer srv.Close()
	s, err := r.service(Config{Provider: "gfs", URL: srv.URL, AppID: "test", Secret: "test"}, false)
	if err != nil {
		t.Fatal(err)
	}
	const dir = "filing/41/license"
	image := Scope{Owner: "tenant41", Dir: dir, Formats: []string{"jpeg", "png"}, MaxBytes: 2 << 20}
	if _, err = s.Prepare(ctx, image, Request{Name: "a.png", ContentType: "image/png", Size: 2<<20 + 1}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	video := Request{Name: "a.mp4", ContentType: "video/mp4", Size: 90}
	if _, err = s.Prepare(ctx, image, video); !errors.Is(err, ErrInvalid) {
		t.Fatal("video in image scope")
	}
	v := Scope{Owner: "tenant41", Dir: "filing/41/promise_video", Formats: []string{"video/mp4"}, MaxBytes: 90}
	if _, err = s.Prepare(ctx, v, video); err != nil {
		t.Fatal("valid video ticket", err)
	}
	video.ContentType = "image/mp4"
	if _, err = s.Prepare(ctx, v, video); !errors.Is(err, ErrInvalid) {
		t.Fatal("image/mp4 accepted")
	}
	for _, tc := range []struct{ url, origin string }{
		{"https://demo.oss-cn-hangzhou.aliyuncs.com/filing/41/license/a.jpg", s.Origin()},
		{"https://test-internal.aliyuncs.com/filing/41/license/a.jpg", s.Origin()},
		{"https://demo.oss-cn-hangzhou-internal.aliyuncs.com/filing/42/license/a.jpg", s.Origin()},
		{"https://demo.oss-cn-hangzhou-internal.aliyuncs.com/filing/41/license/a.jpg", "old"},
	} {
		target = tc.url
		for range 2 {
			m.ExpectQuery("SELECT provider, storage_origin").WithArgs(1).WillReturnRows(sqlmock.NewRows([]string{"provider", "storage_origin", "file_key"}).AddRow("gfs", tc.origin, "42"))
		}
		if _, err = s.ReadForWeChat(ctx, 1, dir, 1024); err == nil {
			t.Error("unsafe read")
		}
		if err = s.Delete(ctx, 1, dir); err == nil {
			t.Error("unsafe delete")
		}
	}
}

func TestMaterialVideoAndOSSDelete(t *testing.T) {
	body := "fake video bytes"
	exists := true
	versioned := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "HEAD":
			if !exists {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Length", "1000000")
		case "GET":
			if r.Header.Get("Range") != "bytes=0-511" {
				t.Error("unbounded video confirmation")
			}
			w.WriteHeader(206)
			_, _ = fmt.Fprint(w, body)
		case "DELETE":
			if versioned {
				w.Header().Set("x-oss-delete-marker", "true")
			}
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	o := newOSS(Config{Provider: "oss", Bucket: "example-bucket", Region: "cn-shanghai", Domain: srv.URL, AccessKeyID: "demo", Secret: "secret"})
	o.cfg.Internal = true
	ctx := t.Context()
	const key = "prefix/filing/41/a.mp4"
	req := Request{Name: "video.mp4", Size: 1000000, ContentType: "video/mp4"}
	if err := o.verify(ctx, key, key, req); !errors.Is(err, ErrInvalid) {
		t.Fatal("fake MP4", err)
	}
	body = "\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp42" + strings.Repeat("x", 488)
	if err := o.verify(ctx, key, key, req); err != nil {
		t.Fatal("valid MP4", err)
	}
	if err := o.delete(ctx, key, "filing/42"); !errors.Is(err, ErrInvalid) {
		t.Fatal("wrong dir", err)
	}
	if err := o.delete(ctx, key, "filing/41"); err == nil {
		t.Fatal("object still exists")
	}
	exists = false
	versioned = true
	if err := o.delete(ctx, key, "filing/41"); err == nil {
		t.Fatal("versioned delete marker accepted")
	}
	versioned = false
	if err := o.delete(ctx, key, "filing/41"); err != nil {
		t.Fatal(err)
	}
}

func TestMaterialStream(t *testing.T) {
	r, m := mockRepo(t)
	ctx := t.Context()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/example-bucket/filing/video.mp4" {
			_, _ = fmt.Fprint(w, "video")
			return
		}
		http.Redirect(w, r, "/example-bucket/filing/video.mp4", http.StatusFound)
	}))
	defer srv.Close()
	s, err := r.service(Config{Provider: "oss", Bucket: "example-bucket", Region: "cn-shanghai", Domain: srv.URL, AccessKeyID: "demo", Secret: "secret"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.OpenForWeChat(ctx, 1, "filing", 5); err == nil {
		t.Fatal("public fallback")
	}
	s.cfg.Internal = true
	for _, tc := range []struct {
		key  string
		size int64
		ok   bool
	}{{"filing/video.mp4", 5, true}, {"filing/video.mp4", 4, false}, {"filing/video.mp4", 6, false}, {"filing/redirect.mp4", 5, false}} {
		m.ExpectQuery("SELECT provider, storage_origin").WithArgs(1).WillReturnRows(sqlmock.NewRows([]string{"provider", "storage_origin", "file_key"}).AddRow("oss", s.Origin(), tc.key))
		body, err := s.OpenForWeChat(ctx, 1, "filing", tc.size)
		if (err == nil) != tc.ok {
			t.Fatal(tc, err)
		}
		if err == nil {
			data, err := io.ReadAll(body)
			_ = body.Close()
			if err != nil || string(data) != "video" {
				t.Fatal("stream", err)
			}
		}
	}
}

func TestOSSDeleteBlocksFormReplay(t *testing.T) {
	r, m := mockRepo(t)
	ctx := t.Context()
	var exists atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.Method {
		case "DELETE":
			exists.Store(false)
			w.WriteHeader(http.StatusNoContent)
		case "HEAD":
			if !exists.Load() {
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			t.Error("unexpected OSS request")
		}
	}))
	defer srv.Close()
	s, err := r.service(Config{Provider: "oss", Bucket: "example-bucket", Region: "cn-shanghai", Domain: srv.URL, AccessKeyID: "demo", Secret: "secret"}, false)
	if err != nil {
		t.Fatal(err)
	}
	s.store.(*ossStore).cfg.Internal = true
	form, err := s.Prepare(ctx, Scope{Dir: "filing/41", Owner: "41", Formats: []string{"png"}, MaxBytes: 1024}, Request{Name: "x.png", Size: 10, ContentType: "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	var policy struct{ Expiration time.Time }
	raw, err := base64.StdEncoding.DecodeString(form.Fields["policy"])
	if err != nil || json.Unmarshal(raw, &policy) != nil {
		t.Fatal("invalid OSS policy", err)
	}
	// 模拟 OSS 只在策略有效且对象不存在时接受同一表单。
	replay := func(at time.Time) bool {
		if !at.Before(policy.Expiration) {
			return false
		}
		return form.Fields["x-oss-forbid-overwrite"] != "true" || exists.CompareAndSwap(false, true)
	}
	issued, err := time.Parse("20060102T150405Z", form.Fields["x-oss-date"])
	if err != nil || !replay(issued) {
		t.Fatal("initial upload", err)
	}
	remove := func(age time.Duration) error {
		m.ExpectQuery("SELECT provider, storage_origin").WithArgs(7).WillReturnRows(sqlmock.NewRows([]string{"provider", "storage_origin", "file_key"}).AddRow("oss", s.Origin(), form.Fields["key"]))
		m.ExpectQuery("SELECT TIMESTAMPDIFF").WithArgs(7).WillReturnRows(sqlmock.NewRows([]string{"age"}).AddRow(age.Microseconds()))
		return s.Delete(ctx, 7, "filing/41")
	}
	lifetime := policy.Expiration.Sub(issued)
	if err = remove(lifetime - time.Microsecond); replay(policy.Expiration.Add(-time.Microsecond)) || !errors.Is(err, ErrUploadActive) || !exists.Load() {
		t.Fatal("live upload form could recreate deleted object")
	}
	if err = remove(lifetime); err != nil || exists.Load() || replay(policy.Expiration) {
		t.Fatal("expired replay or failed cleanup", err)
	}
}
