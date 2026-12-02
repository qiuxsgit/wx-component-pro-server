package adminapi_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const (
	componentTokenRefreshPath  = "/api/admin/v1/platform/component-token/refresh"
	authorizerTokenRefreshPath = "/api/admin/v1/authorizers/wx1234567890abcdef/token/refresh"
)

// 成功路径：回 200 与新的过期时刻，且响应体里不含任何令牌值。
//
// [重要] 「不含令牌」不是靠 handler 记得别写，而是 Registry 的签名里就只有
// time.Time。本用例把一个真的凭据值放进 fake 世界（env.accessToken 会成为
// component_secret 的 Secret.Value），再扫响应体 —— 哪天有人把它接回来就会红。
func TestRefreshComponentTokenReturnsExpiryOnly(t *testing.T) {
	const secret = "SUPER-SECRET-COMPONENT-TOKEN"
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, accessToken: secret})

	w := doAuthed(r, http.MethodPost, componentTokenRefreshPath, "")
	e := decode(t, w)
	if e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}

	var data struct {
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatalf("解 data 失败: %v, data = %s", err, e.Data)
	}
	if want := testTokenExpiresAt.Format("2006-01-02T15:04:05Z"); !strings.HasPrefix(data.ExpiresAt, want) {
		t.Fatalf("expires_at = %q, want 以 %q 开头", data.ExpiresAt, want)
	}
	if strings.Contains(w.Body.String(), secret) {
		t.Fatalf("响应体里出现了令牌值: %s", w.Body.String())
	}
}

// 授权方那条要把路径参数原样传下去。传错（比如抄成 c.Param("id")）时
// lastAppID 会是空串，而单看状态码是看不出来的。
func TestRefreshAuthorizerTokenPassesAppID(t *testing.T) {
	tokens := &fakeTokens{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tokens: tokens})

	if e := decode(t, doAuthed(r, http.MethodPost, authorizerTokenRefreshPath, "")); e.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200, message = %s", e.Code, e.Message)
	}
	if tokens.lastAppID != "wx1234567890abcdef" {
		t.Fatalf("传给刷新的 appid = %q, want wx1234567890abcdef", tokens.lastAppID)
	}
}

// appid 非法必须在进 Registry 之前就挡掉：它会被拼进缓存键与锁键。
func TestRefreshAuthorizerTokenRejectsBadAppID(t *testing.T) {
	tokens := &fakeTokens{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tokens: tokens})

	e := decode(t, doAuthed(r, http.MethodPost,
		"/api/admin/v1/authorizers/bad%20appid/token/refresh", ""))
	if e.Code != http.StatusBadRequest {
		t.Fatalf("code = %d, want 400", e.Code)
	}
	if tokens.lastAppID != "" {
		t.Fatalf("非法 appid 仍被传进刷新: %q", tokens.lastAppID)
	}
}

// tokenFail 的错误分流。每一支的状态码都有具体后果，不能混：
//   - 409：暂时做不了，等一等或让商户操作，运维不必查日志
//   - 400：微信明确拒绝了，errcode 必须带出去，否则无从判断拒绝理由
//   - 500：真实故障，必须走 httpx.Fail 记 slog.Error，吞成 409 等于零线索
func TestTokenRefreshErrorMapping(t *testing.T) {
	cases := []struct {
		name        string
		path        string
		err         error
		wantCode    int
		wantMsgPart string
	}{
		{
			name:        "ticket 未就绪",
			path:        componentTokenRefreshPath,
			err:         fmt.Errorf("token.refreshSync 取号: %w", component.ErrTicketNotReady),
			wantCode:    http.StatusConflict,
			wantMsgPart: "component_verify_ticket",
		},
		{
			name:        "缺 refresh_token",
			path:        authorizerTokenRefreshPath,
			err:         fmt.Errorf("token.refreshSync 取号: %w", authorizer.ErrNeedReauth),
			wantCode:    http.StatusConflict,
			wantMsgPart: "重新授权",
		},
		{
			name:        "微信拒绝",
			path:        componentTokenRefreshPath,
			err:         fmt.Errorf("包一层: %w", &wxopen.APIError{ErrCode: 40125, ErrMsg: "invalid appsecret"}),
			wantCode:    http.StatusBadRequest,
			wantMsgPart: "40125",
		},
		{
			name:        "读库失败",
			path:        componentTokenRefreshPath,
			err:         errors.New("component.Repository.ClearAccessToken: 连不上库"),
			wantCode:    http.StatusInternalServerError,
			wantMsgPart: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRouter(t, testEnv{
				initialized: true,
				loggedIn:    true,
				tokens:      &fakeTokens{err: tc.err},
			})

			e := decode(t, doAuthed(r, http.MethodPost, tc.path, ""))
			if e.Code != tc.wantCode {
				t.Fatalf("code = %d, want %d, message = %s", e.Code, tc.wantCode, e.Message)
			}
			if tc.wantMsgPart != "" && !strings.Contains(e.Message, tc.wantMsgPart) {
				t.Fatalf("message = %q, want 含 %q", e.Message, tc.wantMsgPart)
			}
		})
	}
}

// 未登录不得刷新令牌：这两个端点会真的去打微信、还会清库。
func TestTokenRefreshRequiresSession(t *testing.T) {
	r := newTestRouter(t, testEnv{initialized: true})

	for _, path := range []string{componentTokenRefreshPath, authorizerTokenRefreshPath} {
		if e := decode(t, do(r, http.MethodPost, path, "")); e.Code != http.StatusUnauthorized {
			t.Fatalf("%s code = %d, want 401", path, e.Code)
		}
	}
}
