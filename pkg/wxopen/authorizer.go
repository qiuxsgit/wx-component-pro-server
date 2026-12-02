package wxopen

import (
	"context"
	"net/url"
)

const pathAuthorizerToken = "/cgi-bin/component/api_authorizer_token"

type authorizerTokenReq struct {
	ComponentAppID         string `json:"component_appid"`
	AuthorizerAppID        string `json:"authorizer_appid"`
	AuthorizerRefreshToken string `json:"authorizer_refresh_token"`
}

type authorizerTokenResp struct {
	AuthorizerAccessToken  string `json:"authorizer_access_token"`
	AuthorizerRefreshToken string `json:"authorizer_refresh_token"`
	ExpiresIn              int    `json:"expires_in"`
}

// AuthorizerAccessToken 用 refresh_token 换授权方令牌。
//
// 注意微信会**下发新的 refresh_token**，必须落库覆盖旧值——
// 丢了它就只能让商户重新授权（微信不提供查询接口）。
func (c *Client) AuthorizerAccessToken(ctx context.Context, componentAppID, componentToken, authorizerAppID, refreshToken string) (string, string, int, error) {
	q := url.Values{"component_access_token": {componentToken}}
	req := authorizerTokenReq{
		ComponentAppID:         componentAppID,
		AuthorizerAppID:        authorizerAppID,
		AuthorizerRefreshToken: refreshToken,
	}
	var resp authorizerTokenResp
	if err := c.PostJSON(ctx, pathAuthorizerToken, q, req, &resp); err != nil {
		return "", "", 0, err
	}
	return resp.AuthorizerAccessToken, resp.AuthorizerRefreshToken, resp.ExpiresIn, nil
}
