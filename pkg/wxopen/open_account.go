package wxopen

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// GetOpenAccount 仅在微信明确返回 89002 时以空字符串表示未绑定。
func (c *Client) GetOpenAccount(ctx context.Context, token, appID string) (string, error) {
	id, err := c.openAccount(ctx, "get", token, appID, "")
	var api *APIError
	if errors.As(err, &api) && api.ErrCode == 89002 {
		return "", nil
	}
	return id, err
}

func (c *Client) CreateOpenAccount(ctx context.Context, token, appID string) (string, error) {
	return c.openAccount(ctx, "create", token, appID, "")
}

func (c *Client) BindOpenAccount(ctx context.Context, token, appID, openAppID string) error {
	_, err := c.openAccount(ctx, "bind", token, appID, openAppID)
	return err
}

func (c *Client) UnbindOpenAccount(ctx context.Context, token, appID, openAppID string) error {
	_, err := c.openAccount(ctx, "unbind", token, appID, openAppID)
	return err
}

func (c *Client) openAccount(ctx context.Context, action, token, appID, openAppID string) (string, error) {
	body := map[string]string{"appid": appID}
	if action == "bind" || action == "unbind" {
		body["open_appid"] = openAppID
	}
	var out struct {
		Code      *int   `json:"errcode"`
		OpenAppID string `json:"open_appid"`
	}
	// 禁止跟随 307/308 重放写操作。
	hc := *c.hc
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := Client{baseURL: c.baseURL, hc: &hc}
	err := client.PostJSON(ctx, "/cgi-bin/open/"+action, url.Values{"access_token": {token}}, body, &out)
	if err != nil {
		var api *APIError
		if errors.As(err, &api) {
			return "", &APIError{ErrCode: api.ErrCode}
		}
		return "", err
	}
	if action == "get" || action == "create" {
		if strings.TrimSpace(out.OpenAppID) == "" {
			return "", errors.New("wxopen: 微信响应缺少 open_appid")
		}
		return out.OpenAppID, nil
	}
	if out.Code == nil {
		return "", errors.New("wxopen: 微信响应缺少操作结果")
	}
	return "", nil
}
