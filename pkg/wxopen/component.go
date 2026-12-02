package wxopen

import "context"

// 服务商级接口路径。
const pathComponentToken = "/cgi-bin/component/api_component_token"

type componentTokenReq struct {
	ComponentAppID        string `json:"component_appid"`
	ComponentAppSecret    string `json:"component_appsecret"`
	ComponentVerifyTicket string `json:"component_verify_ticket"`
}

type componentTokenResp struct {
	ComponentAccessToken string `json:"component_access_token"`
	ExpiresIn            int    `json:"expires_in"`
}

// ComponentAccessToken 用最新的 verify_ticket 换服务商令牌。
// 这是唯一不需要既有 token 就能调的接口——所以它用裸 Client。
func (c *Client) ComponentAccessToken(ctx context.Context, appID, appSecret, verifyTicket string) (string, int, error) {
	req := componentTokenReq{
		ComponentAppID:        appID,
		ComponentAppSecret:    appSecret,
		ComponentVerifyTicket: verifyTicket,
	}
	var resp componentTokenResp
	if err := c.PostJSON(ctx, pathComponentToken, nil, req, &resp); err != nil {
		return "", 0, err
	}
	return resp.ComponentAccessToken, resp.ExpiresIn, nil
}
