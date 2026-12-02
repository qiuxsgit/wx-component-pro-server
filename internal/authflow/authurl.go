// Package authflow 承载微信第三方平台的授权链路：预授权码、授权页链接、
// 授权码换授权信息、授权事件处理。
package authflow

import (
	"fmt"
	"net/url"
)

// AuthURLKind 区分授权页的两种形态。
type AuthURLKind string

const (
	// KindPC 是 PC 端扫码授权页。
	KindPC AuthURLKind = "pc"
	// KindMobile 是移动端授权页。
	KindMobile AuthURLKind = "mobile"
)

const (
	authHost       = "https://mp.weixin.qq.com"
	pathLoginPage  = "/cgi-bin/componentloginpage"
	pathBindMobile = "/safe/bindcomponent"
)

// BuildAuthURL 拼授权页链接。
//
// authType：1 公众号 / 2 小程序 / 3 全部。
// redirect_uri 会被 URL 编码——它自身常带 query 参数，不编码会让 & 之后的部分
// 被授权页当成自己的参数，回调时参数丢失。
func BuildAuthURL(kind AuthURLKind, componentAppID, preAuthCode, redirectURI string, authType int) (string, error) {
	switch {
	case componentAppID == "":
		return "", fmt.Errorf("authflow.BuildAuthURL: componentAppID 为空")
	case preAuthCode == "":
		return "", fmt.Errorf("authflow.BuildAuthURL: preAuthCode 为空")
	case redirectURI == "":
		return "", fmt.Errorf("authflow.BuildAuthURL: redirectURI 为空")
	case authType < 1 || authType > 3:
		return "", fmt.Errorf("authflow.BuildAuthURL: auth_type 须为 1/2/3, got %d", authType)
	}

	q := url.Values{
		"component_appid": {componentAppID},
		"pre_auth_code":   {preAuthCode},
		"redirect_uri":    {redirectURI},
		"auth_type":       {fmt.Sprintf("%d", authType)},
	}

	switch kind {
	case KindPC:
		return authHost + pathLoginPage + "?" + q.Encode(), nil
	case KindMobile:
		q.Set("action", "bindcomponent")
		q.Set("no_scan", "1")
		// 微信要求移动端链接以 #wechat_redirect 结尾，缺了在微信内打不开。
		return authHost + pathBindMobile + "?" + q.Encode() + "#wechat_redirect", nil
	default:
		return "", fmt.Errorf("authflow.BuildAuthURL: 未知 kind %q", kind)
	}
}
