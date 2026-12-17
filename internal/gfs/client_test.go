package gfs

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestUploadPolicyMatchesGFS(t *testing.T) {
	client, err := New(Config{URL: "https://gfs.example.com", AppID: "wxcp", AppSecret: "app", PublicReadSecret: "read"})
	if err != nil {
		t.Fatal(err)
	}
	policy := client.IconUploadPolicy("test-ticket")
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

func TestValidateIconChecksTicketPathAndActualImage(t *testing.T) {
	const fileID = int64(9007199254740993)
	const uploadTicket = "test-ticket"
	var objectPath = "/wxcp-site-icons/test-ticket/generated.png"
	var format = "png"
	mime := "image/png"
	var size = 4096
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/read/url/"):
			policy := strings.TrimPrefix(r.URL.Path, "/read/url/")
			raw, err := base64.StdEncoding.DecodeString(policy)
			if err != nil || !strings.Contains(string(raw), `"fileId":9007199254740993`) {
				t.Errorf("read policy = %s, %v", raw, err)
			}
			q := r.URL.Query()
			if q.Get("signature") != md5Hex("read_"+policy+"_"+q.Get("timestamp")+"_"+q.Get("expire")+"_read") {
				t.Error("read signature mismatch")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"val": "https://bucket.oss.example.com" + objectPath}})
		case r.URL.Path == "/alioss/objects/9007199254740993/metadata":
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
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"fileId":9007199254740993,"fileSize":%d,"contentType":%q,"imageMetadata":{"format":%q}}}`, size, mime, format)
		default:
			t.Errorf("unexpected GFS call: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client, err := New(Config{URL: server.URL, AppID: "wxcp", AppSecret: "app", PublicReadSecret: "read"})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.ValidateIcon(context.Background(), fileID, uploadTicket); err != nil {
		t.Fatal(err)
	}
	wrongPath := "/wxcp-site-icons/other/old.png"
	objectPath = wrongPath
	if err := client.ValidateIcon(context.Background(), fileID, uploadTicket); !errors.Is(err, ErrInvalidIcon) {
		t.Fatalf("accepted object outside upload ticket: %v", err)
	}
	objectPath = "/wxcp-site-icons/test-ticket/generated.png"
	format = "gif"
	if err := client.ValidateIcon(context.Background(), fileID, uploadTicket); !errors.Is(err, ErrInvalidIcon) {
		t.Fatalf("accepted falsely labeled PNG: %v", err)
	}
	format = "png"
	size = 512*1024 + 1
	if err := client.ValidateIcon(context.Background(), fileID, uploadTicket); !errors.Is(err, ErrInvalidIcon) {
		t.Fatalf("accepted oversized image: %v", err)
	}
	objectPath = "/wxcp-site-wechat/test-ticket/generated.jpg"
	mime, format = "image/jpeg", "JPEG"
	validate := func() error { return client.ValidateWechatQRCode(context.Background(), fileID, uploadTicket) }
	if validate() == nil {
		t.Fatal("accepted oversized QR")
	}
	size = 512 * 1024
	if err := validate(); err != nil {
		t.Fatal(err)
	}
	if client.ValidateIcon(context.Background(), fileID, uploadTicket) == nil {
		t.Fatal("accepted QR as icon")
	}
	format = "jpg" // GFS 透传 OSS 的 JPEG 格式名。
	if err := validate(); err != nil {
		t.Fatalf("rejected image/jpeg with OSS format jpg: %v", err)
	}
	mime = "image/png"
	if validate() == nil {
		t.Fatal("accepted JPEG with PNG content type")
	}
	mime = "image/jpeg"
	format = "png"
	if validate() == nil {
		t.Fatal("accepted false JPEG")
	}
	objectPath = "/wxcp-site-wechat/test-ticket/generated.png"
	mime, format = "image/png", "jpg"
	if validate() == nil {
		t.Fatal("accepted JPEG as PNG")
	}
	format = "png"
	if err := validate(); err != nil {
		t.Fatal(err)
	}
	objectPath = "/wxcp-site-icons/test-ticket/generated.png"
	if validate() == nil {
		t.Fatal("accepted icon as QR")
	}
	publicURL, err := url.Parse(client.ReadURL(fileID))
	if err != nil || publicURL.Query().Get("expire") != "86400" {
		t.Fatalf("public read URL validity: %v %v", publicURL, err)
	}
}
