package gfs

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUploadObjectPreservesSignedMultipartAndFileID(t *testing.T) {
	const savePath = "wxcp-draft-assets/1/wx-test/{{uuid}}.png"
	const fileID = int64(9007199254740993)
	file := []byte("asset bytes")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/upload" {
			t.Errorf("unexpected upload request: %s %s", r.Method, r.URL.Path)
			return
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			return
		}
		policy := r.FormValue("policy")
		raw, err := base64.StdEncoding.DecodeString(policy)
		if err != nil || !strings.Contains(string(raw), savePath) {
			t.Errorf("policy=%q: %v", raw, err)
		}
		signed := fmt.Sprintf("wxcp_%s_%s_%s_%s_%s", policy, r.FormValue("timestamp"),
			r.FormValue("expire"), r.FormValue("nonce"), md5Hex("app"))
		if r.FormValue("appId") != "wxcp" || r.FormValue("signature") != md5Hex(signed) {
			t.Error("invalid upload signature")
		}
		body, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("read form file: %v", err)
			return
		}
		defer body.Close() //nolint:errcheck // read-only part
		got, err := io.ReadAll(body)
		if err != nil || header.Filename != "draft.png" || !bytes.Equal(got, file) {
			t.Errorf("file %q bytes=%q err=%v", header.Filename, got, err)
		}
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%d}}`, fileID)
	}))
	t.Cleanup(srv.Close)
	client, err := New(Config{URL: srv.URL, AppID: "wxcp", AppSecret: "app", PublicReadSecret: "read"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := client.UploadObject(t.Context(), savePath, "draft.png", file)
	if err != nil || id != fileID {
		t.Fatalf("uploaded id=%d err=%v", id, err)
	}
}

func TestReadObjectUsesSignedAddressAndBoundedBytes(t *testing.T) {
	const fileID = int64(9007199254740993)
	payload := []byte("object bytes")
	var baseURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/read/url/"):
			policy := strings.TrimPrefix(r.URL.Path, "/read/url/")
			raw, err := base64.StdEncoding.DecodeString(policy)
			if err != nil || !strings.Contains(string(raw), `"fileId":9007199254740993`) {
				t.Errorf("read policy=%q: %v", raw, err)
			}
			q := r.URL.Query()
			if q.Get("signature") != md5Hex("read_"+policy+"_"+q.Get("timestamp")+"_"+q.Get("expire")+"_read") {
				t.Error("invalid read signature")
			}
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, baseURL+"/one-object")
		case r.URL.Path == "/one-object":
			_, _ = w.Write(payload)
		default:
			t.Errorf("unexpected object request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	baseURL = srv.URL
	client, err := New(Config{URL: srv.URL, AppID: "wxcp", AppSecret: "app", PublicReadSecret: "read"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := client.ReadObject(t.Context(), fileID, int64(len(payload)))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("read bytes=%q err=%v", got, err)
	}
	if _, err := client.ReadObject(t.Context(), fileID, int64(len(payload)-1)); !errors.Is(err, ErrObjectUnavailable) {
		t.Fatalf("oversize read returned %v", err)
	}
}

func TestResolveURLUsesInternalOSSOnlyForServerRead(t *testing.T) {
	var internal bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(r.URL.Path, "/read/url/"))
		if err != nil || strings.Contains(string(raw), `"internalFlag":1`) != internal {
			t.Errorf("bad policy %s", raw)
		}
		_, _ = fmt.Fprint(w, `{"code":0,"data":{"val":"https://bucket.example.com/pic"}}`)
	}))
	defer srv.Close()
	c, err := New(Config{URL: srv.URL, AppID: "app", AppSecret: "secret", PublicReadSecret: "read"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []bool{false, true} {
		internal = v
		if url, err := c.ResolveURL(t.Context(), 12, internal); err != nil || url != "https://bucket.example.com/pic" {
			t.Fatal("unexpected lookup")
		}
	}
}

func TestDraftURLRequiresWorkspaceAndRequestedNetwork(t *testing.T) {
	const public = "https://bucket.oss-cn-hangzhou.aliyuncs.com"
	const private = "https://bucket.oss-cn-hangzhou-internal.aliyuncs.com"
	const draft = "/wxcp-draft-assets/12/name.png?signature=temporary"
	for _, tc := range []struct {
		address           string
		internal, allowed bool
	}{
		{public + draft, false, true}, {private + draft, true, true}, {private + draft, false, false}, {public + draft, true, false},
		{public + "/wxcp-draft-assets/123/name.png", false, false}, {public + "/wxcp-site-icons/12/name.png", false, false},
		{public + "/wxcp-draft-assets/12/../13/name.png", false, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, tc.address)
		}))
		c, err := New(Config{URL: srv.URL, AppID: "app", AppSecret: "secret", PublicReadSecret: "read"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.DraftURL(t.Context(), 12, 42, tc.internal)
		srv.Close()
		if (err == nil) != tc.allowed || tc.allowed && got != tc.address || !tc.allowed && got != "" {
			t.Errorf("address %q internal %v err=%v", tc.address, tc.internal, err)
		}
	}
}
