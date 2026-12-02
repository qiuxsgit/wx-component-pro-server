package wxopen_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestComponentAccessToken(t *testing.T) {
	var gotBody map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/component/api_component_token" {
			t.Errorf("path = %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = w.Write([]byte(`{"component_access_token":"ctok","expires_in":7200}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	tok, expiresIn, err := c.ComponentAccessToken(context.Background(), "wxappid", "secret", "ticket-abc")
	if err != nil {
		t.Fatalf("ComponentAccessToken() error = %v", err)
	}
	if tok != "ctok" || expiresIn != 7200 {
		t.Fatalf("= %q/%d, want ctok/7200", tok, expiresIn)
	}
	// 三个字段名是微信协议规定的，拼错就永远取不到 token。
	if gotBody["component_appid"] != "wxappid" ||
		gotBody["component_appsecret"] != "secret" ||
		gotBody["component_verify_ticket"] != "ticket-abc" {
		t.Fatalf("请求体 = %v", gotBody)
	}
}

func TestComponentAccessTokenPropagatesAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":40125,"errmsg":"invalid appsecret"}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	if _, _, err := c.ComponentAccessToken(context.Background(), "a", "b", "c"); err == nil {
		t.Fatal("error = nil, want APIError")
	}
}
