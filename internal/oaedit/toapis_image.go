package oaedit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	toAPIsImagePath = "/images/generations"
	maxToAPIsReply  = 1 << 20
)

var (
	ErrToAPIsSubmissionRejected = errors.New("图片生成请求被上游拒绝")
	ErrToAPIsSubmissionUnknown  = errors.New("图片生成提交结果不明")
	ErrToAPIsTaskID             = errors.New("图片生成任务 ID 无效")
)

type ToAPIsImageRequest struct {
	Model       string `json:"model"`
	Prompt      string `json:"prompt"`
	N           int    `json:"n"`
	CallbackURL string `json:"-"`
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
}

// NewToAPIsImageClient creates a client for the asynchronous ToAPIs image API.
func NewToAPIsImageClient(baseURL, key string, client *http.Client) *ToAPIsImageClient {
	if client == nil {
		client = newPublicModelClient()
	}
	apiClient := cloneNoRedirectClient(client)
	return &ToAPIsImageClient{
		baseURL:   strings.TrimRight(baseURL, "/"),
		key:       key,
		apiClient: apiClient,
	}
}

func (c *ToAPIsImageClient) Submit(ctx context.Context, in ToAPIsImageRequest) (result ToAPIsImageTask, err error) {
	in.N = 1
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
		return ToAPIsImageTask{}, fmt.Errorf("task ID mismatch: %w", ErrToAPIsTaskID)
	}
	return task, nil
}

func (c *ToAPIsImageClient) Download(ctx context.Context, resultURL string) ([]byte, error) {
	data, _, err := downloadImage(ctx, c.downloadClient, resultURL)
	return data, err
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
		if !query && rejectedImageSubmission(response.StatusCode, body) {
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
	if len(data) != 1 {
		return ""
	}
	return data[0].URL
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

func cloneNoRedirectClient(client *http.Client) *http.Client {
	clone := *client
	clone.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &clone
}
