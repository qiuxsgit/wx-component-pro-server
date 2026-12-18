package wxopen

import (
	"context"
	"errors"
	"net/url"
)

// ErrOfficialOAuthComponentToken means the code exchange definitively failed
// because WeChat rejected the platform token. It is safe to retry with a fresh token.
var ErrOfficialOAuthComponentToken = errors.New("WeChat rejected the OA component token")

// ErrOfficialOAuthIdentity 表示微信返回的网页身份不完整或前后不一致。
var ErrOfficialOAuthIdentity = errors.New("invalid WeChat web identity")

// OfficialIdentity contains only IDs from this WeChat web authorization.
type OfficialIdentity struct {
	OpenID  string  `json:"openid"`
	UnionID *string `json:"unionid"`
}

// OfficialOAuthIdentity exchanges a code in third-party platform mode.
func (c *Client) OfficialOAuthIdentity(ctx context.Context, appID, code, componentAppID, componentToken string) (OfficialIdentity, error) {
	var token struct {
		OfficialIdentity
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
	}
	q := url.Values{"appid": {appID}, "code": {code}, "grant_type": {"authorization_code"},
		"component_appid": {componentAppID}, "component_access_token": {componentToken}}
	if err := c.GetJSON(ctx, "/sns/oauth2/component/access_token", q, &token); err != nil {
		if IsTokenInvalid(err) {
			return OfficialIdentity{}, ErrOfficialOAuthComponentToken
		}
		return OfficialIdentity{}, errors.New("WeChat web code exchange failed")
	}
	if token.OpenID == "" || token.Scope != "snsapi_userinfo" || token.AccessToken == "" {
		return OfficialIdentity{}, ErrOfficialOAuthIdentity
	}
	id := token.OfficialIdentity
	if id.UnionID == nil || *id.UnionID == "" {
		var info OfficialIdentity
		if err := c.GetJSON(ctx, "/sns/userinfo", url.Values{"access_token": {token.AccessToken}, "openid": {token.OpenID}, "lang": {"zh_CN"}}, &info); err != nil {
			return OfficialIdentity{}, errors.New("WeChat web userinfo unavailable")
		}
		if info.OpenID != token.OpenID {
			return OfficialIdentity{}, ErrOfficialOAuthIdentity
		}
		id.UnionID = info.UnionID
	}
	if id.UnionID != nil && *id.UnionID == "" {
		id.UnionID = nil
	}
	return id, nil
}
