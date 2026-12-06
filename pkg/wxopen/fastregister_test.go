package wxopen_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestFastRegisterMiniProgram(t *testing.T) {
	yes, no := true, false
	for _, test := range []struct {
		name, response, appid, code string
		verified                    *bool
		errCode                     int
		unclear                     bool
	}{
		{name: "boolean", response: `{"appid":"wxnew","authorization_code":"wx-code","is_wx_verify_succ":false}`, appid: "wxnew", code: "wx-code", verified: &no},
		{name: "string", response: `{"appid":"wxnew","is_wx_verify_succ":"true"}`, appid: "wxnew", verified: &yes},
		{name: "missing verification", response: `{"appid":"wxnew","authorization_code":"wx-code"}`, appid: "wxnew", code: "wx-code"},
		{name: "unrecognized verification", response: `{"appid":"wxnew","is_wx_verify_succ":10}`, appid: "wxnew"},
		{name: "rejected", response: `{"errcode":61057,"errmsg":"bad sample-ticket"}`, errCode: 61057},
		{name: "invalid JSON", response: `{"appid":`, unclear: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["ticket"] != "sample-ticket" {
					t.Errorf("invalid registration body: %v", err)
				}
				if r.Method != http.MethodPost || r.URL.Path != "/cgi-bin/account/fastregister" || r.URL.RawQuery != "access_token=sample-source-token" {
					t.Errorf("wrong registration request: %s %s", r.Method, r.URL)
				}
				_, _ = w.Write([]byte(test.response))
			}))
			defer server.Close()
			got, err := wxopen.NewClient(wxopen.WithBaseURL(server.URL)).FastRegisterMiniProgram(context.Background(), "sample-source-token", "sample-ticket")
			var apiErr *wxopen.APIError
			switch {
			case test.errCode != 0:
				if !errors.As(err, &apiErr) || apiErr.ErrCode != test.errCode || strings.Contains(err.Error(), "sample-ticket") {
					t.Fatalf("wanted a sanitized WeChat error: %v", err)
				}
			case test.unclear:
				if err == nil || errors.As(err, &apiErr) {
					t.Fatalf("wanted an uncertain result: %v", err)
				}
			default:
				if err != nil || got.AppID != test.appid || got.AuthorizationCode != test.code ||
					(got.Verified == nil) != (test.verified == nil) || got.Verified != nil && *got.Verified != *test.verified {
					t.Fatalf("registration: %+v, %v", got, err)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("registered %d times", calls.Load())
			}
		})
	}
}

func TestFastRegisterMiniProgramTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(40 * time.Millisecond)
	}))
	defer server.Close()
	client := wxopen.NewClient(wxopen.WithBaseURL(server.URL), wxopen.WithHTTPClient(&http.Client{Timeout: 5 * time.Millisecond}))
	if _, err := client.FastRegisterMiniProgram(context.Background(), "sample-source-token", "sample-ticket"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("wanted deadline error, got %v", err)
	}
}

func TestFastRegisterMiniProgramDoesNotFollowRedirect(t *testing.T) {
	var redirected atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/second" {
			redirected.Store(true)
			_, _ = w.Write([]byte(`{"appid":"wxsecond"}`))
			return
		}
		http.Redirect(w, r, "/second", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	_, err := wxopen.NewClient(wxopen.WithBaseURL(server.URL)).FastRegisterMiniProgram(t.Context(), "token", "ticket")
	if err == nil || redirected.Load() {
		t.Fatalf("registration POST followed a redirect: followed=%v, err=%v", redirected.Load(), err)
	}
}
