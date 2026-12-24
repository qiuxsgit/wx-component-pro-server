package filestorage

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"

	"testing"
)

func TestOSSUploadForm(t *testing.T) {
	cfg := Config{Provider: "oss", Bucket: "demo", Region: "cn-hangzhou", AccessKeyID: "demo", Secret: "secret", Domain: "https://files.example.com", Internal: true}
	s, err := New(nil, nil, nil, localCache()).Test(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Owner: "user-1", Dir: "wxcp-draft-assets/2", MaxBytes: 100, Formats: []string{"png"}}
	f, err := s.Prepare(t.Context(), scope, Request{Name: "a.png", ContentType: "image/png", Size: 25})
	if err != nil {
		t.Fatal(err)
	}
	policy, err := base64.StdEncoding.DecodeString(f.Fields["policy"])
	if err != nil || f.URL != cfg.Domain || len(f.Fields["x-oss-signature"]) != 64 || !strings.HasPrefix(f.Fields["key"], "wxcp/wxcp-draft-assets/2/") {
		t.Fatalf("wrong OSS upload policy %s: %v", policy, err)
	}
	for _, condition := range []string{"image/png", "x-oss-forbid-overwrite", "content-length-range", f.Fields["key"], "OSS4-HMAC-SHA256"} {
		if !strings.Contains(string(policy), condition) {
			t.Errorf("missing %s", condition)
		}
	}
}

func TestOSSDirectoryAndNetwork(t *testing.T) {
	cfg := Config{Provider: "oss", Bucket: "example-bucket", Region: "cn-hangzhou", AccessKeyID: "demo", Secret: "secret", Domain: "https://files.example.com", Internal: true}
	o := newOSS(cfg)
	for _, tc := range []struct {
		use  ReadUse
		host string
	}{
		{Preview, "https://files.example.com/"}, {Fetch, "https://files.example.com/"}, {WeChat, "https://example-bucket.oss-cn-hangzhou-internal.aliyuncs.com/"},
	} {
		addr, err := o.address(t.Context(), "old-prefix/wxcp-draft-assets/2/img.png", "wxcp-draft-assets/2", tc.use)
		if err != nil || !strings.HasPrefix(addr, tc.host) || !strings.Contains(addr, "x-oss-expires=300") {
			t.Errorf("OSS address mismatch for use=%v: %v", tc.use, err)
		}
	}
	for _, key := range []string{"wxcp-draft-assets/22/name.png", "wxcp-draft-assets/2/../3/name.png", "wxcp-projects/2/name.png"} {
		if _, err := o.address(t.Context(), key, "wxcp-draft-assets/2", Fetch); err == nil {
			t.Errorf("accepted wrong key %s", key)
		}
	}
}

func TestOSSRegionalEndpoint(t *testing.T) {
	cfg := Config{Provider: "oss", Bucket: "example-bucket", Region: "cn-shanghai", AccessKeyID: "demo", Secret: "secret"}
	o := newOSS(cfg)
	const host = "https://example-bucket.oss-cn-shanghai.aliyuncs.com"
	if o.form("a.png", Request{Size: 8, ContentType: "image/png"}).URL != host {
		t.Fatal("wrong upload host")
	}
	for _, use := range []ReadUse{Preview, Fetch, WeChat} {
		addr, err := o.address(t.Context(), "new-prefix/folder/file.png", "folder", use)
		if err != nil || !strings.HasPrefix(addr, host+"/new-prefix/folder/file.png?") {
			t.Errorf("wrong host for use=%v, err %v", use, err)
		}
	}
}

func TestOSSClientMetadataReadAndSave(t *testing.T) {
	var versioned atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The SDK uses path-style addressing for loopback IP endpoints.
		if !strings.HasPrefix(r.Header.Get("Authorization"), "OSS4-HMAC-SHA256") || r.URL.Path != "/example-bucket/folder/file.png" {
			t.Errorf("wrong SDK request %q signed %v", r.URL.Path, strings.HasPrefix(r.Header.Get("Authorization"), "OSS4-HMAC-SHA256"))
		}
		switch r.Method {
		case "HEAD":
			if versioned.Load() {
				w.Header().Set("x-oss-version-id", "pending")
			}
			w.Header().Set("Content-Length", "5")
			w.Header().Set("Content-Type", "image/png")
		case "GET":
			if r.URL.Query().Get("x-oss-process") == "image/info" {
				_, _ = fmt.Fprint(w, `{"Format":{"value":"png"},"ImageWidth":{"value":"20"},"ImageHeight":{"value":"10"}}`)
			} else {
				_, _ = fmt.Fprint(w, "image")
			}
		case "PUT":
			if r.Header.Get("x-oss-forbid-overwrite") != "true" {
				t.Error("must not overwrite")
			}
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	}))
	defer srv.Close()
	o := newOSS(Config{Provider: "oss", Bucket: "example-bucket", Region: "cn-shanghai", Domain: srv.URL, AccessKeyID: "demo", Secret: "secret"})
	const key = "folder/file.png"
	req := Request{Size: 5, ContentType: "image/png"}
	if err := o.verify(t.Context(), key, key, req); err != nil {
		t.Fatal(err)
	}
	if _, err := o.save(t.Context(), key, "file.png", []byte("image")); err != nil {
		t.Fatal(err)
	}
	data, err := o.read(t.Context(), key, "folder", 5, false)
	if err != nil || string(data) != "image" {
		t.Fatalf("wrong data %q, %v", data, err)
	}
	versioned.Store(true)
	if err := o.verify(t.Context(), key, key, req); !errors.Is(err, ErrInvalid) {
		t.Fatalf("must reject a versioned browser upload, got %v", err)
	}
}
