package oaedit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/publicnetwork"
)

const (
	toAPIsImagePath = "/images/generations"
	maxToAPIsImage  = 10 << 20
	maxToAPIsPixels = 40_000_000
	maxToAPIsReply  = 1 << 20
)

var (
	ErrToAPIsSubmissionRejected = errors.New("图片生成请求被上游拒绝")
	ErrToAPIsSubmissionUnknown  = errors.New("图片生成提交结果不明")
	ErrToAPIsImageDownload      = errors.New("图片结果下载失败")
	ErrToAPIsTaskID             = errors.New("图片生成任务 ID 无效")
)

type ToAPIsImageRequest struct {
	Model       string `json:"model"`
	Prompt      string `json:"prompt"`
	N           int    `json:"n"`
	CallbackURL string `json:"callback_url,omitempty"`
}

type ToAPIsImageTask struct {
	ID            string
	Model         string
	State         string
	ResultURL     string
	ErrorCode     string
	BillingStatus string
	Credits       string
	CostUSD       string
	Usage         json.RawMessage
	CreatedAt     int64
	FinishedAt    int64
	CompletedAt   int64
	ExpiresAt     int64
}

type ToAPIsSubmissionError struct {
	Class      error
	StatusCode int
}

func (e *ToAPIsSubmissionError) Error() string {
	if e == nil || e.Class == nil {
		return "图片生成提交失败"
	}
	return e.Class.Error()
}

func (e *ToAPIsSubmissionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Class
}

type ToAPIsImageClient struct {
	baseURL        string
	key            string
	apiClient      *http.Client
	downloadClient *http.Client
	callbackURL    string
}

// NewToAPIsImageClient creates a client for the asynchronous ToAPIs image API.
// The optional callback URL is included only when it is a valid HTTPS URL.
func NewToAPIsImageClient(baseURL, key string, client *http.Client, callbackURL ...string) *ToAPIsImageClient {
	if client == nil {
		client = newToAPIsPublicClient()
	}
	apiClient := cloneNoRedirectClient(client)
	downloadClient := newToAPIsPublicClient()
	downloadClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	configuredCallback := ""
	if len(callbackURL) > 0 && validToAPIsCallbackURL(callbackURL[0]) {
		configuredCallback = callbackURL[0]
	}
	return &ToAPIsImageClient{
		baseURL:        strings.TrimRight(baseURL, "/"),
		key:            key,
		apiClient:      apiClient,
		downloadClient: downloadClient,
		callbackURL:    configuredCallback,
	}
}

func (c *ToAPIsImageClient) Submit(ctx context.Context, in ToAPIsImageRequest) (result ToAPIsImageTask, err error) {
	in.N = 1
	if in.CallbackURL == "" {
		in.CallbackURL = c.callbackURL
	} else if !validToAPIsCallbackURL(in.CallbackURL) {
		in.CallbackURL = ""
	}
	body, err := json.Marshal(in)
	if err != nil {
		return ToAPIsImageTask{}, &ToAPIsSubmissionError{Class: ErrToAPIsSubmissionUnknown}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+toAPIsImagePath, bytes.NewReader(body))
	if err != nil {
		return ToAPIsImageTask{}, &ToAPIsSubmissionError{Class: ErrToAPIsSubmissionUnknown}
	}
	request.Header.Set("Authorization", "Bearer "+c.key)
	request.Header.Set("Content-Type", "application/json")
	access := beginExchange(request, body)
	defer func() { access.finish(ctx, c.key, result.ID, err) }()
	response, err := access.do(c.apiClient, request)
	if err != nil {
		if ctx.Err() != nil {
			return ToAPIsImageTask{}, ctx.Err()
		}
		return ToAPIsImageTask{}, &ToAPIsSubmissionError{Class: ErrToAPIsSubmissionUnknown}
	}
	defer response.Body.Close() //nolint:errcheck // response body is read-only.
	return decodeToAPIsTaskResponse(response, false)
}

// QueryToAPIsImage uses the provider only while its saved connection still matches the attempt.
func (r *ModelRepository) QueryToAPIsImage(ctx context.Context, providerID int64, base string, digest []byte, taskID string) (ToAPIsImageTask, error) {
	p, err := readProvider(ctx, r.db, providerID)
	if err != nil {
		return ToAPIsImageTask{}, err
	}
	if p.Platform != "toapis" || p.BaseURL != base {
		return ToAPIsImageTask{}, ErrToAPIsConnectionChanged
	}
	key, err := r.box.Open(p.key)
	if err != nil {
		return ToAPIsImageTask{}, err
	}
	hash := sha256.Sum256([]byte(key))
	if subtle.ConstantTimeCompare(hash[:], digest) != 1 {
		return ToAPIsImageTask{}, ErrToAPIsConnectionChanged
	}
	client, err := r.providerClient(p.BaseURL)
	if err != nil {
		return ToAPIsImageTask{}, err
	}
	return NewToAPIsImageClient(p.BaseURL, key, client).Query(ctx, taskID)
}

var ErrToAPIsConnectionChanged = errors.New("ToAPIs 连接已变更，原图片任务需要核对")

func (c *ToAPIsImageClient) Query(ctx context.Context, taskID string) (result ToAPIsImageTask, err error) {
	if !validToAPIsTaskID(taskID) {
		return ToAPIsImageTask{}, ErrToAPIsTaskID
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+toAPIsImagePath+"/"+taskID, nil)
	if err != nil {
		return ToAPIsImageTask{}, err
	}
	request.Header.Set("Authorization", "Bearer "+c.key)
	request.Header.Set("Accept", "application/json")
	access := beginExchange(request, nil)
	defer func() { access.finish(ctx, c.key, result.ID, err) }()
	response, err := access.do(c.apiClient, request)
	if err != nil {
		if ctx.Err() != nil {
			return ToAPIsImageTask{}, ctx.Err()
		}
		return ToAPIsImageTask{}, ErrToAPIsSubmissionUnknown
	}
	defer response.Body.Close() //nolint:errcheck // response body is read-only.
	task, err := decodeToAPIsTaskResponse(response, true)
	if err != nil {
		return ToAPIsImageTask{}, err
	}
	if task.ID != taskID {
		return ToAPIsImageTask{}, fmt.Errorf("task ID mismatch: 图片生成任务 ID 与请求不一致")
	}
	return task, nil
}

func (c *ToAPIsImageClient) Download(ctx context.Context, resultURL string) ([]byte, error) {
	parsed, err := url.Parse(resultURL)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, ErrToAPIsImageDownload
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, ErrToAPIsImageDownload
	}
	response, err := c.downloadClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrToAPIsImageDownload
	}
	defer response.Body.Close() //nolint:errcheck // response body is read-only.
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, ErrToAPIsImageDownload
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxToAPIsImage+1))
	if err != nil || len(body) > maxToAPIsImage {
		return nil, ErrToAPIsImageDownload
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || (format != "png" && format != "jpeg") || config.Width <= 0 || config.Height <= 0 || config.Width > maxToAPIsPixels/config.Height {
		return nil, ErrToAPIsImageDownload
	}
	if _, _, err := image.Decode(bytes.NewReader(body)); err != nil {
		return nil, ErrToAPIsImageDownload
	}
	return body, nil
}

func decodeToAPIsTaskResponse(response *http.Response, query bool) (ToAPIsImageTask, error) {
	body, err := io.ReadAll(io.LimitReader(response.Body, maxToAPIsReply+1))
	if err != nil || len(body) > maxToAPIsReply {
		if query {
			return ToAPIsImageTask{}, ErrToAPIsSubmissionUnknown
		}
		return ToAPIsImageTask{}, &ToAPIsSubmissionError{StatusCode: response.StatusCode, Class: ErrToAPIsSubmissionUnknown}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		if response.StatusCode >= http.StatusBadRequest && response.StatusCode < http.StatusInternalServerError && structuredToAPIsError(body) {
			return ToAPIsImageTask{}, &ToAPIsSubmissionError{StatusCode: response.StatusCode, Class: ErrToAPIsSubmissionRejected}
		}
		if query {
			return ToAPIsImageTask{}, ErrToAPIsSubmissionUnknown
		}
		return ToAPIsImageTask{}, &ToAPIsSubmissionError{StatusCode: response.StatusCode, Class: ErrToAPIsSubmissionUnknown}
	}
	var raw toAPIsTaskResponse
	if err := json.Unmarshal(body, &raw); err != nil || !validToAPIsTaskID(raw.ID) {
		if query {
			return ToAPIsImageTask{}, ErrToAPIsSubmissionUnknown
		}
		return ToAPIsImageTask{}, &ToAPIsSubmissionError{StatusCode: response.StatusCode, Class: ErrToAPIsSubmissionUnknown}
	}
	return raw.task(), nil
}

type toAPIsTaskResponse struct {
	ID          string `json:"id"`
	Object      string `json:"object"`
	Status      string `json:"status"`
	Model       string `json:"model"`
	CreatedAt   int64  `json:"created_at"`
	FinishedAt  int64  `json:"finished_at"`
	CompletedAt int64  `json:"completed_at"`
	ExpiresAt   int64  `json:"expires_at"`
	Error       struct {
		Code string `json:"code"`
	} `json:"error"`
	Result struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	} `json:"result"`
	Billing struct {
		Status  string `json:"status"`
		Credits string `json:"credits"`
		CostUSD string `json:"cost_usd"`
	} `json:"billing"`
	Usage json.RawMessage `json:"usage"`
}

func (r toAPIsTaskResponse) task() ToAPIsImageTask {
	return ToAPIsImageTask{
		ID: r.ID, Model: r.Model, State: r.Status, ResultURL: firstToAPIsResultURL(r.Result.Data),
		ErrorCode: r.Error.Code, BillingStatus: r.Billing.Status, Credits: r.Billing.Credits,
		CostUSD: r.Billing.CostUSD, Usage: r.Usage, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt,
		CompletedAt: r.CompletedAt, ExpiresAt: r.ExpiresAt,
	}
}

func firstToAPIsResultURL(data []struct {
	URL string `json:"url"`
}) string {
	if len(data) == 0 {
		return ""
	}
	return data[0].URL
}

func structuredToAPIsError(body []byte) bool {
	var response struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &response) == nil && strings.TrimSpace(response.Error.Code) != ""
}

func validToAPIsTaskID(value string) bool {
	if len(value) < 1 || len(value) > 128 {
		return false
	}
	for _, char := range []byte(value) {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-' {
			continue
		}
		return false
	}
	return true
}

func validToAPIsCallbackURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != "" && parsed.User == nil && parsed.Fragment == ""
}

func cloneNoRedirectClient(client *http.Client) *http.Client {
	clone := *client
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &clone
}

func newToAPIsPublicClient() *http.Client {
	dialer := &net.Dialer{Control: publicnetwork.CheckSocket}
	return &http.Client{Transport: &http.Transport{DialContext: dialer.DialContext}}
}
