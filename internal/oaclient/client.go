// Package oaclient delivers verified platform events to the OA service.
package oaclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/accesskey"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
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

// AnalyticsError retains only the HTTP status and an allowlisted stage.
type AnalyticsError struct {
	Status int
	Stage  string
}

func (e *AnalyticsError) Error() string {
	return fmt.Sprintf("公众号%s异常（HTTP %d）", e.Stage, e.Status)
}

func (c *Client) call(ctx context.Context, method string, input, out any) error {
	budget := 5 * time.Second
	if method == "reply" || method == "fans" {
		budget = 1500 * time.Millisecond
	}
	if method == "mcp" {
		budget = 30 * time.Second
	}
	if method == "reconcile" || method == "analytics" {
		budget = 60 * time.Second
	}
	if method == "publish/run-due" {
		budget = 250 * time.Second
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
		if method == "analytics" && errors.Is(err, context.DeadlineExceeded) {
			return context.DeadlineExceeded
		}
		return errors.New("公众号服务连接失败")
	}
	defer res.Body.Close() //nolint:errcheck // response
	if res.StatusCode != 200 {
		if method == "analytics" {
			stage := "统计服务"
			switch res.Header.Get("X-Analytics-Stage") {
			case "account":
				stage = "账号复核"
			case "export":
				stage = "统计导出"
			}
			return &AnalyticsError{Status: res.StatusCode, Stage: stage}
		}
		return errors.New("公众号服务处理失败")
	}
	limit := int64(1 << 20)
	if method == "mcp" || method == "analytics" {
		limit = 32 << 20
	}
	if method == "unionid" {
		data, err := io.ReadAll(io.LimitReader(res.Body, 4097))
		if err != nil || len(data) > 4096 || json.Unmarshal(data, out) != nil {
			return errors.New("公众号身份查询响应无效")
		}
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, limit)).Decode(out)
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

// MCP calls the fixed signed business route. The personal bearer never leaves the provider.
func (c *Client) MCP(ctx context.Context, input any, out any) error {
	return c.call(ctx, "mcp", input, out)
}

func (c *Client) Analytics(ctx context.Context, input, out any) error {
	return c.call(ctx, "analytics", input, out)
}

type UnionIDRequest struct {
	TenantID  string `json:"tenant_id"`
	AppID     string `json:"appid"`
	Ownership string `json:"ownership_binding"`
	BindingID string `json:"binding_id"`
	OpenAppID string `json:"open_appid"`
	OpenID    string `json:"openid"`
}
type UnionIDResult struct {
	Status  string `json:"status"`
	UnionID string `json:"unionid,omitempty"`
}

func (c *Client) UnionID(ctx context.Context, in UnionIDRequest) (UnionIDResult, error) {
	var out UnionIDResult
	if c == nil {
		return out, errors.New("公众号服务未配置")
	}
	if err := c.call(ctx, "unionid", in, &out); err != nil {
		return UnionIDResult{}, err
	}
	switch out.Status {
	case "found":
		if strings.TrimSpace(out.UnionID) != "" {
			return out, nil
		}
	case "missing", "conflict", "changed", "forbidden":
		if out.UnionID == "" {
			return out, nil
		}
	}
	return UnionIDResult{}, errors.New("公众号身份查询响应无效")
}

type PublishStats struct {
	Mode    string `json:"mode"`
	Due     int    `json:"due"`
	Claimed int    `json:"claimed"`
	Failed  int    `json:"failed"`
	Backlog int    `json:"backlog"`
}

func (c *Client) RunPublishDue(ctx context.Context) (PublishStats, error) {
	var stats PublishStats
	err := c.call(ctx, "publish/run-due", struct{}{}, &stats)
	return stats, err
}
