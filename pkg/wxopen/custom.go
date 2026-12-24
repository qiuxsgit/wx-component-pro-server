package wxopen

import (
	"context"
	"net/url"
)

// SendCustomText 使用公众号或小程序的授权方令牌发送文本客服消息。
func (c *Client) SendCustomText(ctx context.Context, token, openID, content string) error {
	body := map[string]any{
		"touser":  openID,
		"msgtype": "text",
		"text":    map[string]string{"content": content},
	}
	return c.PostJSON(ctx, "/cgi-bin/message/custom/send", url.Values{"access_token": {token}}, body, &struct{}{})
}
