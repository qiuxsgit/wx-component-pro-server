package wxopen_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type tokenResp struct {
	AccessToken string `json:"component_access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

func TestPostJSONDecodesSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s, want POST", r.Method)
		}
		if got := r.URL.Path; got != "/cgi-bin/component/api_component_token" {
			t.Errorf("path = %s", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"component_access_token":"tok","expires_in":7200}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	var out tokenResp
	if err := c.PostJSON(context.Background(), "/cgi-bin/component/api_component_token", nil,
		map[string]string{"component_appid": "wx1"}, &out); err != nil {
		t.Fatalf("PostJSON() error = %v", err)
	}
	if out.AccessToken != "tok" || out.ExpiresIn != 7200 {
		t.Fatalf("out = %+v, want tok/7200", out)
	}
}

// 微信的错误响应是 HTTP 200 + JSON 里带 errcode，必须能识别成 APIError。
func TestPostJSONTurnsErrcodeIntoAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":40001,"errmsg":"invalid credential"}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	var out tokenResp
	err := c.PostJSON(context.Background(), "/any", nil, nil, &out)
	if err == nil {
		t.Fatal("PostJSON() error = nil, want APIError")
	}

	var apiErr *wxopen.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %v, want *wxopen.APIError", err)
	}
	if apiErr.ErrCode != 40001 || apiErr.ErrMsg != "invalid credential" {
		t.Fatalf("APIError = %+v, want 40001/invalid credential", apiErr)
	}
	if !wxopen.IsTokenInvalid(err) {
		t.Fatal("IsTokenInvalid() = false, want true for 40001")
	}
}

func TestIsTokenInvalid(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "40001 凭据无效", err: &wxopen.APIError{ErrCode: 40001}, want: true},
		{name: "42001 已过期", err: &wxopen.APIError{ErrCode: 42001}, want: true},
		{name: "40014 不合法", err: &wxopen.APIError{ErrCode: 40014}, want: true},
		{name: "其它微信错误", err: &wxopen.APIError{ErrCode: 40013}, want: false},
		{name: "非 APIError", err: errors.New("boom"), want: false},
		{name: "nil", err: nil, want: false},
		{name: "被 fmt.Errorf(%w) 包装的 40001", err: fmt.Errorf("wrap: %w", &wxopen.APIError{ErrCode: 40001}), want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := wxopen.IsTokenInvalid(tc.err); got != tc.want {
				t.Fatalf("IsTokenInvalid() = %v, want %v", got, tc.want)
			}
		})
	}
}

// errcode:0 是微信的"成功"，不得当成错误。
func TestPostJSONTreatsErrcodeZeroAsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok","component_access_token":"tok","expires_in":7200}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	var out tokenResp
	if err := c.PostJSON(context.Background(), "/any", nil, nil, &out); err != nil {
		t.Fatalf("PostJSON() error = %v, want nil", err)
	}
	if out.AccessToken != "tok" {
		t.Fatalf("out.AccessToken = %q, want tok", out.AccessToken)
	}
}

func TestGetJSONPassesQuery(t *testing.T) {
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query()
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	var out struct{}
	q := url.Values{"component_access_token": {"tok"}, "appid": {"wx1"}}
	if err := c.GetJSON(context.Background(), "/wxa/gettemplatelist", q, &out); err != nil {
		t.Fatalf("GetJSON() error = %v", err)
	}
	if gotQuery.Get("component_access_token") != "tok" || gotQuery.Get("appid") != "wx1" {
		t.Fatalf("query = %v", gotQuery)
	}
}

// C1 回归测试：http.Client.Do 失败时 *url.Error.Error() 带完整请求 URL（含 query 里的
// component_access_token/access_token）。超时/连不上/DNS 抖动是生产常态，不是边缘情况——
// 若客户端把这个错误原样冒泡，凭据就会顺着调用方的 slog.Error 明文落进日志文件，
// 直接违反 CLAUDE.md「微信凭据安全」。
//
// 这条测试是防止将来有人"简化"掉 do() 里那段剥离逻辑的唯一保障：一旦有人把
// errors.As(err, &uerr) 那几行删掉，本测试必须失败。
func TestDoStripsCredentialFromTransportTimeoutError(t *testing.T) {
	const secretToken = "SECRET_COMPONENT_TOKEN_abc123"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// 远大于下面客户端的超时，确保 c.hc.Do 必然因超时失败而不是碰巧响应完成。
		time.Sleep(200 * time.Millisecond)
	}))
	defer srv.Close()

	c := wxopen.NewClient(
		wxopen.WithBaseURL(srv.URL),
		wxopen.WithHTTPClient(&http.Client{Timeout: 5 * time.Millisecond}),
	)

	var out struct{}
	q := url.Values{"component_access_token": {secretToken}}
	err := c.GetJSON(context.Background(), "/cgi-bin/component/api_get_authorizer_list", q, &out)
	if err == nil {
		t.Fatal("GetJSON() error = nil, want 超时错误")
	}
	if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("error 泄露了 query 里的凭据，必须先剥离再冒泡: %v", err)
	}
}

func TestPostJSONNon2xxIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	c := wxopen.NewClient(wxopen.WithBaseURL(srv.URL))

	var out tokenResp
	if err := c.PostJSON(context.Background(), "/any", nil, nil, &out); err == nil {
		t.Fatal("PostJSON() error = nil, want error for 502")
	}
}
