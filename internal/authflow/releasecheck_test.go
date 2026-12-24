package authflow_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestReleaseCheckTemporaryToken(t *testing.T) {
	const valid = `{"authorization_info":{"authorizer_appid":"wx570bc396a51b8ff8","authorizer_access_token":"temp","authorizer_refresh_token":"unused"}}`
	for _, tc := range []struct {
		name, auth, reply, wantErr string
		sends                      int32
	}{
		{"ok", valid, `{"errcode":0,"errmsg":"ok"}`, "", 1},
		{"wrong account", strings.Replace(valid, "wx570bc396a51b8ff8", "other", 1), "", "账号", 0},
		{"missing token", strings.Replace(valid, "temp", "", 1), "", "令牌", 0},
		{"exchange failed", `{"errcode":61023,"errmsg":"code:123"}`, "", "61023", 0},
		{"send failed", valid, `{"errcode":48001,"errmsg":"temp code:123"}`, "48001", 1},
		{"invalid response", valid, "bad json", "发送", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls, sends atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" {
					t.Error(r.Method)
				}
				switch r.URL.Path {
				case "/cgi-bin/component/api_query_auth":
					calls.Add(1)
					var body map[string]string
					if json.NewDecoder(r.Body).Decode(&body) != nil || body["component_appid"] != "component" ||
						body["authorization_code"] != "code:123" || r.URL.Query().Get("component_access_token") != "ct" {
						t.Error("兑换参数不匹配")
					}
					_, _ = fmt.Fprint(w, tc.auth)
				case "/cgi-bin/message/custom/send":
					sends.Add(1)
					var body struct {
						ToUser, MsgType string
						Text            struct{ Content string }
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || r.URL.Query().Get("access_token") != "temp" ||
						body.ToUser != "fan" || body.MsgType != "text" || body.Text.Content != "code:123_from_api" {
						t.Errorf("客服请求不匹配: %+v", body)
					}
					_, _ = fmt.Fprint(w, tc.reply)
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer server.Close()
			store := &recordingStore{}
			svc := authflow.NewService(wxopen.NewClient(wxopen.WithBaseURL(server.URL)), &fakeCompToken{tok: "ct"}, store, "component", discard(), cache.NewLocal())
			err := svc.ReplyReleaseCheck(t.Context(), "wx570bc396a51b8ff8", "fan", "code:123")
			if (err != nil) != (tc.wantErr != "") || err != nil && (!strings.Contains(err.Error(), tc.wantErr) ||
				strings.Contains(err.Error(), "temp") || strings.Contains(err.Error(), "code:123")) {
				t.Fatalf("err=%v, want %q and no secrets", err, tc.wantErr)
			}
			if len(store.order) != 0 || calls.Load() != 1 || sends.Load() != tc.sends {
				t.Fatalf("store=%v exchange=%d send=%d", store.order, calls.Load(), sends.Load())
			}
		})
	}
}
