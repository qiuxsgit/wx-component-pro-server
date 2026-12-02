package authflow_test

import (
	"net/url"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
)

func TestBuildAuthURLPC(t *testing.T) {
	got, err := authflow.BuildAuthURL(authflow.KindPC, "wxcomp", "pac123",
		"https://example.com/cb?a=1&b=2", 3)
	if err != nil {
		t.Fatalf("BuildAuthURL() error = %v", err)
	}

	u, err := url.Parse(got)
	if err != nil {
		t.Fatalf("产生的不是合法 URL: %v", err)
	}
	if u.Host != "mp.weixin.qq.com" || u.Path != "/cgi-bin/componentloginpage" {
		t.Fatalf("host/path = %s%s", u.Host, u.Path)
	}
	q := u.Query()
	if q.Get("component_appid") != "wxcomp" || q.Get("pre_auth_code") != "pac123" {
		t.Fatalf("query = %v", q)
	}
	if q.Get("auth_type") != "3" {
		t.Fatalf("auth_type = %q, want 3", q.Get("auth_type"))
	}
	// redirect_uri 必须被正确编码——它自己带 query 参数，不编码会把 & 后面的部分
	// 变成授权页自己的参数，回调时丢参数。
	if q.Get("redirect_uri") != "https://example.com/cb?a=1&b=2" {
		t.Fatalf("redirect_uri 解码后 = %q，编码有误", q.Get("redirect_uri"))
	}
}

func TestBuildAuthURLMobile(t *testing.T) {
	got, err := authflow.BuildAuthURL(authflow.KindMobile, "wxcomp", "pac123", "https://e.com/cb", 2)
	if err != nil {
		t.Fatalf("BuildAuthURL() error = %v", err)
	}
	if !strings.Contains(got, "/safe/bindcomponent") {
		t.Fatalf("移动端应走 bindcomponent, got %s", got)
	}
	if !strings.Contains(got, "action=bindcomponent") || !strings.Contains(got, "no_scan=1") {
		t.Fatalf("移动端缺少必需参数: %s", got)
	}
	// 微信要求移动端链接以 #wechat_redirect 结尾，缺了会打不开。
	if !strings.HasSuffix(got, "#wechat_redirect") {
		t.Fatalf("移动端链接必须以 #wechat_redirect 结尾, got %s", got)
	}
}

func TestBuildAuthURLRejectsBadInput(t *testing.T) {
	cases := []struct {
		name        string
		kind        authflow.AuthURLKind
		componentID string
		preAuthCode string
		redirectURI string
		authType    int
	}{
		{name: "auth_type 非法", kind: authflow.KindPC, componentID: "c", preAuthCode: "p", redirectURI: "https://e.com", authType: 4},
		{name: "auth_type 为 0", kind: authflow.KindPC, componentID: "c", preAuthCode: "p", redirectURI: "https://e.com", authType: 0},
		{name: "缺 componentAppID", kind: authflow.KindPC, componentID: "", preAuthCode: "p", redirectURI: "https://e.com", authType: 1},
		{name: "缺 preAuthCode", kind: authflow.KindPC, componentID: "c", preAuthCode: "", redirectURI: "https://e.com", authType: 1},
		{name: "缺 redirectURI", kind: authflow.KindPC, componentID: "c", preAuthCode: "p", redirectURI: "", authType: 1},
		{name: "未知 kind", kind: authflow.AuthURLKind("bogus"), componentID: "c", preAuthCode: "p", redirectURI: "https://e.com", authType: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := authflow.BuildAuthURL(tc.kind, tc.componentID, tc.preAuthCode, tc.redirectURI, tc.authType); err == nil {
				t.Fatal("error = nil, want error")
			}
		})
	}
}
