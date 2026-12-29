package wxopen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// defaultBaseURL 是微信开放平台的接口根地址。测试通过 WithBaseURL 指向 httptest。
const defaultBaseURL = "https://api.weixin.qq.com"

// maxRespBytes 限制单次响应读取量，防止异常响应撑爆内存。
const maxRespBytes = 4 << 20

// Client 是微信接口的裸客户端：不持有任何 token，token 由调用方作为参数传入。
// 这样"签发 token"本身也能用它，避免 token 与客户端互相依赖。
type Client struct {
	baseURL string
	hc      *http.Client
}

// Option 配置 Client。
type Option func(*Client)

// WithBaseURL 覆盖接口根地址（测试用）。
func WithBaseURL(u string) Option {
	return func(c *Client) { c.baseURL = u }
}

// WithHTTPClient 覆盖底层 http.Client（超时、代理等）。
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) { c.hc = hc }
}

// NewClient 构造客户端。默认 10 秒超时——微信接口偶发慢，但下游调用方可能不缓存也不重试，
// 拖太久等同于故障，宁可快速失败。
func NewClient(opts ...Option) *Client {
	c := &Client{
		baseURL: defaultBaseURL,
		hc:      &http.Client{Timeout: 10 * time.Second},
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// PostJSON 以 JSON 体 POST，并把响应解进 out。
func (c *Client) PostJSON(ctx context.Context, path string, query url.Values, reqBody, out any) error {
	var body io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("wxopen.PostJSON(%s) 编码请求体: %w", path, err)
		}
		body = bytes.NewReader(b)
	}
	return c.do(ctx, http.MethodPost, path, query, body, "application/json", out)
}

// GetJSON 以 GET 请求并把响应解进 out。
func (c *Client) GetJSON(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, "", out)
}

// GetRaw 以 GET 请求并返回**原始响应体**与 Content-Type。
//
// 存在的唯一理由：/wxa/get_qrcode 成功时返回图片二进制而不是 JSON
// （能力清单 §1.5 记下的踩坑点），走不了 do() 的 JSON 解析路径。
//
// [重要] 失败时微信仍然返回 JSON（HTTP 200 + errcode），所以拿到 body 后必须
// 先探一次 errcode 再当图片用 —— 不探的话前端会收到一张"内容是错误 JSON 的 png"。
func (c *Client) GetRaw(ctx context.Context, path string, query url.Values) ([]byte, string, error) {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", fmt.Errorf("wxopen.GetRaw(%s) 构造请求: %w", path, err)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		// 与 do() 同理：剥掉 *url.Error 里带凭据的完整 URL。
		var uerr *url.Error
		if errors.As(err, &uerr) {
			return nil, "", fmt.Errorf("wxopen.GetRaw(%s): %w", path, uerr.Err)
		}
		return nil, "", fmt.Errorf("wxopen.GetRaw(%s): %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // 只读响应体，关闭失败无后续影响

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return nil, "", fmt.Errorf("wxopen.GetRaw(%s) 读取响应: %w", path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("wxopen.GetRaw(%s): HTTP %d", path, resp.StatusCode)
	}

	// 只在响应看起来像 JSON 时才探错误码：图片二进制里恰好以 '{' 开头的概率为零，
	// 但真按 JSON 解一遍二进制会白烧 CPU。
	if len(raw) > 0 && raw[0] == '{' {
		var probe struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
		}
		if err := json.Unmarshal(raw, &probe); err == nil && probe.ErrCode != 0 {
			return nil, "", &APIError{ErrCode: probe.ErrCode, ErrMsg: probe.ErrMsg}
		}
	}

	return raw, resp.Header.Get("Content-Type"), nil
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string, out any) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return fmt.Errorf("wxopen.do(%s %s) 构造请求: %w", method, path, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		// http.Client.Do 失败时返回的 *url.Error.Error() 是 `Op URL: Err`——URL 是完整请求 URL，
		// 含 query 里的 component_access_token/access_token（authorizer.go、api.go 都把凭据放
		// 进了 query）。超时/连不上/DNS 抖动是生产常态，不剥离就会把凭据明文写进调用方的日志
		// （internal/innerapi/handler.go、internal/token/refresher.go 的 slog.Error）。
		// 只取 uerr.Err（根因），丢弃 Op 与 URL；修在这一层可一次性覆盖所有把凭据放进 query
		// 的调用点，不用逐个补丁。
		var uerr *url.Error
		if errors.As(err, &uerr) {
			return fmt.Errorf("wxopen.do(%s %s): %w", method, path, uerr.Err)
		}
		return fmt.Errorf("wxopen.do(%s %s): %w", method, path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // 只读响应体，关闭失败无后续影响

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes))
	if err != nil {
		return fmt.Errorf("wxopen.do(%s %s) 读取响应: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("wxopen.do(%s %s): HTTP %d", method, path, resp.StatusCode)
	}

	// 微信的错误响应 HTTP 状态仍是 200，错误码在 JSON 体里，必须先探一层。
	var probe struct {
		ErrCode int             `json:"errcode"`
		ErrMsg  json.RawMessage `json:"errmsg"`
	}
	if err := json.Unmarshal(raw, &probe); err == nil && probe.ErrCode != 0 {
		apiErr := &APIError{ErrCode: probe.ErrCode}
		// errmsg 格式异常时，仍保留有效的微信错误码。
		_ = json.Unmarshal(probe.ErrMsg, &apiErr.ErrMsg)
		if result, ok := out.(interface{ setFilingHints([]FilingHint) }); ok {
			var details struct {
				Hints []FilingHint `json:"hints"`
			}
			if json.Unmarshal(raw, &details) == nil {
				result.setFilingHints(details.Hints)
			}
		}
		if result, ok := out.(*componentDomainResponse); ok && probe.ErrCode == 9410016 {
			// 微信拒绝域名时同时返回无效项，解析失败仍保留原错误码。
			_ = json.Unmarshal(raw, result)
		}
		return apiErr
	}

	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("wxopen.do(%s %s) 解析响应: %w", method, path, err)
		}
	}
	return nil
}
