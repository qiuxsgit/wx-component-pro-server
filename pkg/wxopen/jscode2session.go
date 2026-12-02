package wxopen

import (
	"context"
	"net/url"
)

const pathJsCode2Session = "/sns/component/jscode2session"

// SessionResult 是小程序登录换取的会话信息。
//
// [边界] 本服务只返回这三个值，**不建用户、不发会话、不碰邀请关系**——
// 用户体系归下游业务服务。
type SessionResult struct {
	OpenID     string `json:"openid"`
	UnionID    string `json:"unionid"`
	SessionKey string `json:"session_key"`
}

// JsCode2Session 用小程序登录 code 换 openid/unionid/session_key。
//
// [注] 这个接口与本包其它接口不同：走 **GET**，且第三方平台模式下需要额外带
// component_appid 查询参数（能力清单 §1.5 记录的踩坑点）。
func (c *Client) JsCode2Session(ctx context.Context, componentToken, componentAppID, authorizerAppID, jsCode string) (*SessionResult, error) {
	q := url.Values{
		"appid":                  {authorizerAppID},
		"js_code":                {jsCode},
		"grant_type":             {"authorization_code"},
		"component_appid":        {componentAppID},
		"component_access_token": {componentToken},
	}

	var resp SessionResult
	if err := c.GetJSON(ctx, pathJsCode2Session, q, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}
