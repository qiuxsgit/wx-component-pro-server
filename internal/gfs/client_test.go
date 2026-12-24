package gfs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestUploadPolicyMatchesGFS(t *testing.T) {
	client, err := New(Config{URL: "https://gfs.example.com", AppID: "wxcp", AppSecret: "app"})
	if err != nil {
		t.Fatal(err)
	}
	policy := client.UploadPolicy("wxcp-site-icons/test-ticket/{{uuid}}.png")
	p := policy.PolicyData
	raw, err := base64.StdEncoding.DecodeString(p.Policy)
	if err != nil || string(raw) != `{"savePath":"wxcp-site-icons/test-ticket/{{uuid}}.png","downloadTimeout":0}` {
		t.Fatalf("GFS upload policy = %s, %v", raw, err)
	}
	signed := fmt.Sprintf("wxcp_%s_%d_%d_%s_d2a57dc1d883fd21fb9951699df71cc7", p.Policy, p.Timestamp, p.Expire, p.Nonce)
	if policy.GFSHost != "https://gfs.example.com" || p.AppID != "wxcp" || p.Expire != 60 || p.Signature != md5Hex(signed) {
		t.Fatalf("policy = %+v", policy)
	}
}

func TestMetadataAndV2Policy(t *testing.T) {
	const fileID = int64(9007199254740993)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/alioss/objects/9007199254740993/metadata" {
			t.Error("wrong metadata path")
		}
		parts := strings.Split(r.Header.Get("AccessToken"), ".")
		if len(parts) != 3 || parts[0] != "d3hjcA" {
			t.Error("invalid SDK access token")
		} else {
			expiry, _ := base64.RawURLEncoding.DecodeString(parts[1])
			mac := hmac.New(sha256.New, []byte("d2a57dc1d883fd21fb9951699df71cc7"))
			_, _ = mac.Write(append([]byte("wxcp"), expiry...))
			if parts[2] != base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) {
				t.Error("SDK access token signature mismatch")
			}
		}

		_, _ = fmt.Fprint(w, `{"code":0,"data":{"fileId":9007199254740993,"fileSize":123,"contentType":"image/png","imageMetadata":{"format":"png","imageWidth":"20","imageHeight":"10"}}}`)
	}))
	defer server.Close()
	client, err := New(Config{URL: server.URL, AppID: "wxcp", AppSecret: "app"})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := client.Metadata(context.Background(), fileID)
	if err != nil || meta.Size != 123 || meta.Image.Width != "20" {
		t.Fatalf("metadata: %+v %v", meta, err)
	}
	u, err := url.Parse(client.ReadURL(fileID))
	if err != nil || u.Query().Get("expire") != "300" || u.Query().Get("appId") != "wxcp" {
		t.Fatal("wrong read query")
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(u.Path, "/v2/read/"))
	if err != nil || string(data) != `{"fileId":9007199254740993}` {
		t.Fatalf("wrong policy %s", data)
	}
}
