// Package oaclient delivers verified platform events to the OA service.
package oaclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

type Client struct {
	base   string
	signer *accesskey.Signer
	http   *http.Client
}

func New(base, key, secret string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || base != u.Scheme+"://"+u.Host || (u.Scheme != "https" && u.Scheme != "http") || key == "" || len(secret) < 32 {
		return nil, errors.New("公众号服务须配置 OA_SERVICE_URL 和服务间签名凭据")
	}
	return &Client{base: base, signer: accesskey.NewSigner(key, secret), http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *Client) call(ctx context.Context, method string, input, out any) error {
	budget := 5 * time.Second
	if method == "reply" || method == "fans" {
		budget = 1500 * time.Millisecond
	}
	if method == "reconcile" {
		budget = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/internal/oa/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if err = c.signer.Sign(req, body); err != nil {
		return err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return errors.New("公众号服务连接失败")
	}
	defer res.Body.Close() //nolint:errcheck // response
	if res.StatusCode != 200 {
		return errors.New("公众号服务处理失败")
	}
	return json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
}

func (c *Client) Handle(ctx context.Context, m *callback.Message) error {
	return c.call(ctx, "publish", struct {
		AuthorizerAppid, Event string
		Raw                    []byte
	}{m.AuthorizerAppid, m.Event, m.Raw}, &struct{}{})
}

type Accounts interface {
	OABinding(context.Context, int64, string) (string, error)
	GetProfile(context.Context, string) (*authorizer.Profile, error)
}

type Delivery struct {
	OA       *Client
	Accounts Accounts
	Next     callback.ReplyingHandler
}

func canReply(m *callback.Message) bool {
	switch m.MsgType {
	case "event":
		switch strings.ToLower(m.Event) {
		case "subscribe", "click", "scan":
			return true
		}
	case "text", "image", "voice", "video", "location", "link":
		return true
	}
	return false
}

func (d Delivery) HandleWithReply(ctx context.Context, m *callback.Message, info callback.Delivery) ([]byte, error) {
	fanEvent := m.MsgType == "event" && (strings.EqualFold(m.Event, "subscribe") || strings.EqualFold(m.Event, "unsubscribe"))
	replyable := canReply(m)
	if d.OA == nil || (!replyable && !fanEvent) || info.TenantID == nil || info.Attempt == callback.AttemptReplay || m.FromUserName == "" || m.ToUserName == "" {
		return d.Next.HandleWithReply(ctx, m, info)
	}
	tid := *info.TenantID
	binding, err := d.Accounts.OABinding(ctx, tid, m.AuthorizerAppid)
	if errors.Is(err, authorizer.ErrNotFound) {
		return d.Next.HandleWithReply(ctx, m, info)
	}
	if err != nil {
		return nil, err
	}
	p, err := d.Accounts.GetProfile(ctx, m.AuthorizerAppid)
	if err != nil {
		return nil, err
	}
	if p.UserName != "" && p.UserName != m.ToUserName {
		return d.Next.HandleWithReply(ctx, m, info)
	}
	in := struct {
		TenantID int64
		Binding  string
		Message  *callback.Message
	}{tid, binding, m}
	var fanErr error
	if fanEvent {
		fanErr = d.OA.call(ctx, "fans", in, &struct{}{})
	}
	if replyable {
		var result struct{ Reply []byte }
		if err := d.OA.call(ctx, "reply", in, &result); err != nil {
			return nil, err
		}
		if len(result.Reply) > 0 {
			return result.Reply, fanErr
		}
	}
	// 即使同步失败仍按约定下推。优先返回同步失败，以免下游未配置时被标记为跳过。
	reply, err := d.Next.HandleWithReply(ctx, m, info)
	if fanErr != nil {
		return nil, fanErr
	}
	return reply, err
}

type ImageReconcileStats struct {
	Processed int `json:"processed"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Pending   int `json:"pending"`
	Skipped   int `json:"skipped"`
}

func (c *Client) Reconcile(ctx context.Context, limit int) (ImageReconcileStats, error) {
	var result ImageReconcileStats
	err := c.call(ctx, "reconcile", struct{ Limit int }{limit}, &result)
	return result, err
}

func (c *Client) ToAPIsWebhookProvider(ctx context.Context, taskID string) (int64, bool, error) {
	var out struct {
		Provider int64
		Disabled bool
	}
	err := c.call(ctx, "image-provider", struct{ TaskID string }{taskID}, &out)
	return out.Provider, out.Disabled, err
}

func (c *Client) ReceiveToAPIsWebhook(ctx context.Context, provider int64, event string, task oaedit.ToAPIsImageTask) error {
	return c.call(ctx, "image-receipt", struct {
		Provider int64
		Event    string
		Task     oaedit.ToAPIsImageTask
	}{provider, event, task}, &struct{}{})
}
