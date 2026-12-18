package wxopen

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOfficialOAuthRejectsExpiredComponentToken(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, `{"errcode":42001,"errmsg":"sensitive-upstream-value"}`); err != nil {
			t.Errorf("write: %v", err)
		}
	}))
	defer s.Close()
	_, err := NewClient(WithBaseURL(s.URL)).OfficialOAuthIdentity(t.Context(), "wx1", "code", "wx_cp", "token")
	if !errors.Is(err, ErrOfficialOAuthComponentToken) || strings.Contains(err.Error(), "sensitive-upstream-value") {
		t.Fatalf("expected a sanitized component-token error: %v", err)
	}
}

func TestOfficialOAuthIdentity(t *testing.T) {
	for _, userinfo := range []string{`{"openid":"User1","unionid":"Union1"}`, `{"openid":"Other","unionid":"Union1"}`, `{"openid":"User1"}`} {
		t.Run(userinfo, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				var response string
				switch r.URL.Path {
				case "/sns/oauth2/component/access_token":
					if r.Method != "GET" || query.Get("appid") != "wx1" || query.Get("code") != "wechat-code" || query.Get("component_appid") != "wx_cp" || query.Get("component_access_token") != "component-token" || query.Get("grant_type") != "authorization_code" {
						t.Error("unexpected component token exchange request")
					}
					response = `{"openid":"User1","access_token":"personal-token","scope":"snsapi_userinfo"}`
				case "/sns/userinfo":
					if query.Get("access_token") != "personal-token" || query.Get("openid") != "User1" {
						t.Error("userinfo did not use the per-user token")
					}
					response = userinfo
				default:
					t.Error("unexpected request path")
				}
				if _, err := io.WriteString(w, response); err != nil {
					t.Errorf("write: %v", err)
				}
			}))
			defer s.Close()
			x := NewClient(WithBaseURL(s.URL))
			got, err := x.OfficialOAuthIdentity(context.Background(), "wx1", "wechat-code", "wx_cp", "component-token")
			if strings.Contains(userinfo, "Other") {
				if err == nil {
					t.Fatal("accepted mismatched OpenID")
				}
				return
			}
			if err != nil || got.OpenID != "User1" {
				t.Fatalf("bad identity: %+v, %v", got, err)
			}
			if strings.Contains(userinfo, "Union1") {
				if got.UnionID == nil || *got.UnionID != "Union1" {
					t.Fatal("missing UnionID")
				}
			} else if got.UnionID != nil {
				t.Fatal("missing UnionID must remain null")
			}
		})
	}
}
