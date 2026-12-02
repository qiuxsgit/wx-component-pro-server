package wxopen

import (
	"context"
	"net/url"
)

// TokenProvider 供 facade 取用与作废服务商令牌。
// 接口定义在消费方（本包），由 internal/component 实现——本包不 import internal。
type TokenProvider interface {
	ComponentToken(ctx context.Context) (string, error)
	InvalidateComponentToken(ctx context.Context) error
}

// ComponentAPI 是需要 component_access_token 的接口 facade：
// 自动注入 token，并在令牌失效时作废缓存、重取、**重试一次**。
type ComponentAPI struct {
	c  *Client
	tp TokenProvider
}

// NewComponentAPI 构造 facade。
func NewComponentAPI(c *Client, tp TokenProvider) *ComponentAPI {
	return &ComponentAPI{c: c, tp: tp}
}

// PostWithToken 带 token POST。只重试一次：微信的 token 类错误若持续出现，
// 无限重试只会把接口打爆并放大故障。
func (a *ComponentAPI) PostWithToken(ctx context.Context, path string, reqBody, out any) error {
	err := a.postOnce(ctx, path, reqBody, out)
	if err == nil || !IsTokenInvalid(err) {
		return err
	}
	if invErr := a.tp.InvalidateComponentToken(ctx); invErr != nil {
		return invErr
	}
	return a.postOnce(ctx, path, reqBody, out)
}

func (a *ComponentAPI) postOnce(ctx context.Context, path string, reqBody, out any) error {
	tok, err := a.tp.ComponentToken(ctx)
	if err != nil {
		return err
	}
	return a.c.PostJSON(ctx, path, url.Values{"access_token": {tok}}, reqBody, out)
}
