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

func TestAuthorizerAccessToken(t *testing.T) {
	var gotBody map[string]string
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/component/api_authorizer_token" {
			t.Errorf("path = %s", r.URL.Path)
		}
		gotQuery = r.URL.Query().Get("component_access_token")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = w.Write([]byte(`{"authorizer_access_token":"atok","authorizer_refresh_token":"newrt","expires_in":7200}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	at, rt, expiresIn, err := c.AuthorizerAccessToken(context.Background(), "compid", "ctok", "authid", "oldrt")
	if err != nil {
		t.Fatalf("AuthorizerAccessToken() error = %v", err)
	}
	if at != "atok" || rt != "newrt" || expiresIn != 7200 {
		t.Fatalf("= %q/%q/%d", at, rt, expiresIn)
	}
	// component_access_token 走 query，三个业务字段走 body——微信协议如此。
	if gotQuery != "ctok" {
		t.Fatalf("query component_access_token = %q, want ctok", gotQuery)
	}
	if gotBody["component_appid"] != "compid" ||
		gotBody["authorizer_appid"] != "authid" ||
		gotBody["authorizer_refresh_token"] != "oldrt" {
		t.Fatalf("请求体 = %v", gotBody)
	}
}
