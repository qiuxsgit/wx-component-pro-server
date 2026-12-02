package wxopen_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestJsCode2Session(t *testing.T) {
	var gotQuery url.Values
	var gotMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotQuery = r.URL.Query()
		if r.URL.Path != "/sns/component/jscode2session" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"openid":"o1","unionid":"u1","session_key":"sk1"}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	got, err := c.JsCode2Session(context.Background(), "ctok", "wxcomp", "wxauth", "jscode")
	if err != nil {
		t.Fatalf("JsCode2Session() error = %v", err)
	}
	if got.OpenID != "o1" || got.UnionID != "u1" || got.SessionKey != "sk1" {
		t.Fatalf("SessionResult = %+v", got)
	}
	// 这个接口走 GET，与本包其它接口不同。
	if gotMethod != http.MethodGet {
		t.Fatalf("method = %s, want GET", gotMethod)
	}
	// 五个 query 参数缺一不可，尤其 component_appid 是第三方平台模式特有的。
	for _, k := range []string{"appid", "js_code", "grant_type", "component_appid", "component_access_token"} {
		if gotQuery.Get(k) == "" {
			t.Fatalf("query 缺少 %s: %v", k, gotQuery)
		}
	}
	if gotQuery.Get("appid") != "wxauth" {
		t.Fatalf("appid = %q, want 授权方 appid", gotQuery.Get("appid"))
	}
	if gotQuery.Get("grant_type") != "authorization_code" {
		t.Fatalf("grant_type = %q", gotQuery.Get("grant_type"))
	}
}
