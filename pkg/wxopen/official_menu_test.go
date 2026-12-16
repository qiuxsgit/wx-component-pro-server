package wxopen

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOfficialMenuEndpoints(t *testing.T) {
	const large = "1234567890123456789012345"
	buttons := []MenuButton{{Name: "入口", Type: "click", Key: "home"}}
	rule := MenuRule{TagID: OfficialID(large), ClientPlatformType: "2"}
	const buttonBody = `"button":[{"type":"click","name":"入口","key":"home"}]`
	for _, tc := range []struct {
		name, method, path, request, response string
		run                                   func(*testing.T, *Client)
	}{
		{"get", "GET", "menu/get", "", `{"menu":{"button":[{"name":"老菜单","type":"old_type","legacy":{"a":1}}]},"conditionalmenu":[{"button":[{"name":"链接","type":"view","url":"https://example.com"}],"menuid":` + large + `,"matchrule":{"tag_id":"42","client_platform_type":3,"sex":"1"},"legacy_flag":true}]}`, func(t *testing.T, c *Client) {
			got, err := c.GetMenus(context.Background(), "secret")
			if err != nil || got.Menu == nil || len(got.ConditionalMenu) != 1 {
				t.Fatalf("menu list = %+v, %v", got, err)
			}
			conditional := got.ConditionalMenu[0]
			if string(conditional.MenuID) != large || conditional.MatchRule.TagID != "42" || conditional.MatchRule.ClientPlatformType != "3" {
				t.Fatalf("conditional menu = %+v, %+v", conditional, conditional.MatchRule)
			}
			encoded, err := json.Marshal(got)
			if err != nil || !strings.Contains(string(encoded), `"legacy":{"a":1}`) || !strings.Contains(string(encoded), `"sex":"1"`) || !strings.Contains(string(encoded), `"legacy_flag":true`) || !strings.Contains(string(encoded), `"menuid":"`+large+`"`) {
				t.Fatalf("round trip = %s, %v", encoded, err)
			}
		}},
		{"empty", "GET", "menu/get", "", `{"errcode":46003,"errmsg":"menu no exist"}`, func(t *testing.T, c *Client) {
			got, err := c.GetMenus(context.Background(), "secret")
			if err != nil || got.Menu != nil || len(got.ConditionalMenu) != 0 {
				t.Fatalf("empty list = %+v, %v", got, err)
			}
		}},
		{"missing menu", "GET", "menu/get", "", `{"errcode":0}`, func(t *testing.T, c *Client) {
			_, err := c.GetMenus(context.Background(), "secret")
			requireMenuError(t, err)
		}},
		{"get failure with malformed message", "GET", "menu/get", "", `{"errcode":40003,"errmsg":{},"menu":{"button":[{"name":"入口"}]}}`, func(t *testing.T, c *Client) {
			got, err := c.GetMenus(context.Background(), "secret")
			var api *APIError
			if got.Menu != nil || !errors.As(err, &api) || api.ErrCode != 40003 {
				t.Fatalf("get result = %+v, %v", got, err)
			}
		}},
		{"missing conditional ID", "GET", "menu/get", "", `{"menu":{"button":[{"name":"菜单"}]},"conditionalmenu":[{"button":[{"name":"链接"}],"matchrule":{"tag_id":"42"}}]}`, func(t *testing.T, c *Client) {
			_, err := c.GetMenus(context.Background(), "secret")
			requireMenuError(t, err)
		}},
		{"current", "GET", "get_current_selfmenu_info", "", `{"is_menu_open":1,"selfmenu_info":{"button":[{"name":"菜单","sub_button":{"list":[{"name":"旧图文","type":"news","value":"id","news_info":{"list":[{"title":"原文"}]}}]}}]}}`, func(t *testing.T, c *Client) {
			got, err := c.CurrentMenu(context.Background(), "secret")
			if err != nil || !got.IsMenuOpen || !strings.Contains(string(got.SelfMenuInfo), `"sub_button":{"list":[`) || !strings.Contains(string(got.SelfMenuInfo), `"title":"原文"`) {
				t.Fatalf("current = %+v, %v", got, err)
			}
		}},
		{"closed", "GET", "get_current_selfmenu_info", "", `{"is_menu_open":0}`, func(t *testing.T, c *Client) {
			got, err := c.CurrentMenu(context.Background(), "secret")
			if err != nil || got.IsMenuOpen {
				t.Fatalf("closed = %+v, %v", got, err)
			}
		}},
		{"missing current", "GET", "get_current_selfmenu_info", "", `{"is_menu_open":1}`, func(t *testing.T, c *Client) {
			_, err := c.CurrentMenu(context.Background(), "secret")
			requireMenuError(t, err)
		}},
		{"create", "POST", "menu/create", "{" + buttonBody + "}", `{"errcode":0,"errmsg":"ok"}`, func(t *testing.T, c *Client) {
			if err := c.CreateMenu(context.Background(), "secret", buttons); err != nil {
				t.Fatal(err)
			}
		}},
		{"unconfirmed create", "POST", "menu/create", "{" + buttonBody + "}", `{}`, func(t *testing.T, c *Client) {
			requireMenuError(t, c.CreateMenu(context.Background(), "secret", buttons))
		}},
		{"add", "POST", "menu/addconditional", "{" + buttonBody + `,"matchrule":{"tag_id":"` + large + `","client_platform_type":"2"}}`, `{"menuid":` + large + `}`, func(t *testing.T, c *Client) {
			got, err := c.AddConditional(context.Background(), "secret", buttons, rule)
			if err != nil || string(got) != large {
				t.Fatalf("menuid = %q, %v", got, err)
			}
		}},
		{"missing new ID", "POST", "menu/addconditional", "", `{"errcode":0}`, func(t *testing.T, c *Client) {
			_, err := c.AddConditional(context.Background(), "secret", buttons, rule)
			requireMenuError(t, err)
		}},
		{"add failure with malformed message", "POST", "menu/addconditional", "", `{"errcode":40003,"errmsg":{},"menuid":"12"}`, func(t *testing.T, c *Client) {
			id, err := c.AddConditional(context.Background(), "secret", buttons, rule)
			var api *APIError
			if id != "" || !errors.As(err, &api) || api.ErrCode != 40003 {
				t.Fatalf("add result = %q, %v", id, err)
			}
		}},
		{"delete conditional", "POST", "menu/delconditional", `{"menuid":"` + large + `"}`, `{"errcode":0}`, func(t *testing.T, c *Client) {
			if err := c.DeleteConditional(context.Background(), "secret", OfficialID(large)); err != nil {
				t.Fatal(err)
			}
		}},
		{"delete", "GET", "menu/delete", "", `{"errcode":0}`, func(t *testing.T, c *Client) {
			if err := c.DeleteMenu(context.Background(), "secret"); err != nil {
				t.Fatal(err)
			}
		}},
		{"delete failure", "GET", "menu/delete", "", `{"errcode":46003,"errmsg":"menu no exist"}`, func(t *testing.T, c *Client) {
			err := c.DeleteMenu(context.Background(), "secret")
			var api *APIError
			if !errors.As(err, &api) || api.ErrCode != 46003 {
				t.Fatalf("delete error = %v", err)
			}
		}},
		{"delete failure with malformed message", "GET", "menu/delete", "", `{"errcode":40003,"errmsg":{}}`, func(t *testing.T, c *Client) {
			err := c.DeleteMenu(context.Background(), "secret")
			var api *APIError
			if !errors.As(err, &api) || api.ErrCode != 40003 {
				t.Fatalf("delete error = %v", err)
			}
		}},
		{"match without ID", "POST", "menu/trymatch", `{"user_id":"test-openid"}`, "{" + buttonBody + "}", func(t *testing.T, c *Client) {
			got, err := c.TryMatch(context.Background(), "secret", "test-openid")
			if err != nil || len(got.Button) != 1 || got.MenuID != "" {
				t.Fatalf("match = %+v, %v", got, err)
			}
		}},
		{"missing matched buttons", "POST", "menu/trymatch", "", `{"errcode":0}`, func(t *testing.T, c *Client) {
			_, err := c.TryMatch(context.Background(), "secret", "test-openid")
			requireMenuError(t, err)
		}},
		{"match failure", "POST", "menu/trymatch", "", `{"errcode":40003,"errmsg":"invalid test-openid from secret"}`, func(t *testing.T, c *Client) {
			_, err := c.TryMatch(context.Background(), "secret", "test-openid")
			var api *APIError
			if !errors.As(err, &api) || api.ErrCode != 40003 || strings.Contains(err.Error(), "test-openid") || strings.Contains(err.Error(), "secret") {
				t.Fatalf("match error = %v", err)
			}
		}},
		{"tags", "GET", "tags/get", "", `{"tags":[{"id":` + large + `,"name":"客户","count":5},{"id":"3","name":"测试"}]}`, func(t *testing.T, c *Client) {
			got, err := c.MenuTags(context.Background(), "secret")
			if err != nil || len(got) != 2 || string(got[0].ID) != large || got[0].Name != "客户" || got[1].ID != "3" {
				t.Fatalf("tags = %+v, %v", got, err)
			}
			encoded, err := json.Marshal(got)
			if err != nil || strings.Contains(string(encoded), "count") {
				t.Fatalf("tags response = %s, %v", encoded, err)
			}
		}},
		{"missing tags", "GET", "tags/get", "", `{"errcode":0}`, func(t *testing.T, c *Client) {
			_, err := c.MenuTags(context.Background(), "secret")
			requireMenuError(t, err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != tc.method || r.URL.Path != "/cgi-bin/"+tc.path || r.URL.Query().Get("access_token") != "secret" {
					t.Errorf("request = %s %s", r.Method, r.URL)
				}
				if tc.request != "" || r.Method == "GET" {
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != tc.request {
						t.Errorf("request body = %s, %v, want %s", body, err, tc.request)
					}
				}
				_, _ = io.WriteString(w, tc.response)
			}))
			defer srv.Close()
			tc.run(t, NewClient(WithBaseURL(srv.URL)))
		})
	}
}

func requireMenuError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a menu response error")
	}
}

func TestDeleteMenuUsesFreshConnectionAndDoesNotFollowRedirect(t *testing.T) {
	readConn := make(chan string, 1)
	deleteConn := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/menu/get":
			readConn <- r.RemoteAddr
			_, _ = io.WriteString(w, `{"menu":{"button":[{"name":"入口","type":"click","key":"home"}]}}`)
		case "/cgi-bin/menu/delete":
			deleteConn <- r.RemoteAddr
			http.Redirect(w, r, "/redirected", http.StatusFound)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			_, _ = io.WriteString(w, `{"errcode":0}`)
		}
	}))
	defer srv.Close()

	c := NewClient(WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	ctx := context.Background()
	if _, err := c.GetMenus(ctx, "secret"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteMenu(ctx, "secret"); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Errorf("delete error = %v, want HTTP 302", err)
	}
	if got, previous := <-deleteConn, <-readConn; got == previous {
		t.Errorf("delete reused the read connection %s", got)
	}
}
