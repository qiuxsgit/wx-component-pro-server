package wxopen

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

type FastRegistration struct {
	AppID             string
	AuthorizationCode string
	Verified          *bool
}

// FastRegisterMiniProgram submits the source account's single-use ticket once.
func (c *Client) FastRegisterMiniProgram(ctx context.Context, token, ticket string) (FastRegistration, error) {
	var response struct {
		AppID             string          `json:"appid"`
		AuthorizationCode string          `json:"authorization_code"`
		Verified          json.RawMessage `json:"is_wx_verify_succ"`
	}
	hc := *c.hc
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := Client{baseURL: c.baseURL, hc: &hc}
	err := client.PostJSON(ctx, "/cgi-bin/account/fastregister", url.Values{"access_token": {token}}, map[string]string{"ticket": ticket}, &response)
	if err != nil {
		var rejected *APIError
		switch {
		case errors.As(err, &rejected):
			return FastRegistration{}, &APIError{ErrCode: rejected.ErrCode}
		case errors.Is(err, context.DeadlineExceeded):
			return FastRegistration{}, context.DeadlineExceeded
		case errors.Is(err, context.Canceled):
			return FastRegistration{}, context.Canceled
		default:
			return FastRegistration{}, errors.New("wxopen: 无法确认微信注册响应")
		}
	}
	result := FastRegistration{AppID: response.AppID, AuthorizationCode: response.AuthorizationCode}
	switch string(response.Verified) {
	case "true", `"true"`:
		v := true
		result.Verified = &v
	case "false", `"false"`:
		v := false
		result.Verified = &v
	}
	return result, nil
}
