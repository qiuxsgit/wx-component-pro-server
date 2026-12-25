package oaedit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type ModelAccess struct {
	ID              int64     `json:"id,string"`
	WorkspaceID     int64     `json:"workspace_id,string"`
	WorkspaceName   string    `json:"workspace_name"`
	UserID          int64     `json:"user_id,string"`
	UserName        string    `json:"user_name"`
	AppID           string    `json:"appid"`
	RunKey          string    `json:"run_key"`
	Round           int       `json:"round_no"`
	Operation       string    `json:"operation"`
	AgentName       string    `json:"agent_name"`
	ProviderName    string    `json:"provider_name"`
	Model           string    `json:"model"`
	StartedAt       time.Time `json:"started_at"`
	DurationMS      int64     `json:"duration_ms"`
	HTTPStatus      int       `json:"http_status"`
	State           string    `json:"state"`
	RequestID       string    `json:"request_id"`
	ClientRequestID string    `json:"client_request_id"`
	Truncated       bool      `json:"truncated"`
	Method          string    `json:"method"`
	AccessPayload
}

type AccessPayload struct {
	Endpoint     string `json:"endpoint,omitempty"`
	RequestBody  string `json:"request_body,omitempty"`
	ResponseBody string `json:"response_body,omitempty"`
	Failure      string `json:"failure,omitempty"`
}

type AccessWriter func(context.Context, ModelAccess) error
type accessKey struct{}
type accessScope struct {
	meta ModelAccess
	save AccessWriter
}

func WithModelAccess(ctx context.Context, meta ModelAccess, save AccessWriter) context.Context {
	return context.WithValue(ctx, accessKey{}, accessScope{meta, save})
}

type exchange struct {
	accessScope
	body      strings.Builder
	transport error
}

// Image results can contain signed URLs and large Base64 payloads.
func (a ModelAccess) imageCall() bool {
	return a.Operation == "generate_cover" || a.Operation == "generate_image" || a.Operation == "query_image"
}

func beginExchange(req *http.Request, payload []byte) *exchange {
	scope, ok := req.Context().Value(accessKey{}).(accessScope)
	if !ok || scope.save == nil {
		return nil
	}
	a := &scope.meta
	a.Method = req.Method
	a.Endpoint = req.URL.Scheme + "://" + req.URL.Host + req.URL.EscapedPath()
	a.ClientRequestID = req.Header.Get("X-Client-Request-Id")
	a.RequestBody = string(payload)
	a.StartedAt = time.Now()
	return &exchange{accessScope: scope}
}

// Bound the copy only. A long stream must continue to reach the original reader.
const maxAccessBody = 16 << 20

func (x *exchange) Write(p []byte) (int, error) {
	n := min(len(p), maxAccessBody-x.body.Len())
	x.meta.Truncated = x.meta.Truncated || n < len(p)
	x.body.Write(p[:n])
	return len(p), nil
}

func (x *exchange) do(client *http.Client, req *http.Request) (*http.Response, error) {
	res, err := client.Do(req)
	if x != nil {
		if err != nil {
			// Keep the transport cause for operators, excluding the URL in the outer error.
			var transport *url.Error
			if errors.As(err, &transport) {
				x.transport = transport.Err
			} else {
				x.transport = err
			}
		} else {
			x.capture(res)
		}
	}
	return res, err
}

func (x *exchange) capture(res *http.Response) {
	x.meta.HTTPStatus = res.StatusCode
	x.meta.RequestID = res.Header.Get("X-Request-Id")
	if x.meta.RequestID == "" {
		x.meta.RequestID = res.Header.Get("X-Tt-Logid")
	}
	if x.meta.imageCall() && res.StatusCode < http.StatusBadRequest {
		return
	}
	res.Body = struct {
		io.Reader
		io.Closer
	}{io.TeeReader(res.Body, x), res.Body}
}

// Both text and synchronous image clients normally skip rejected response bodies.
func (x *exchange) readRejection(res *http.Response) {
	if x != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20+1))
	}
}

func (x *exchange) finish(ctx context.Context, key, requestID string, err error) {
	if x == nil {
		return
	}
	a := x.meta
	a.DurationMS = time.Since(a.StartedAt).Milliseconds()
	a.State = "success"
	if x.transport != nil {
		err = x.transport
	}
	if err != nil {
		a.State = "failed"
		a.Failure = err.Error()
		if errors.Is(err, context.Canceled) {
			a.State = "canceled"
		}
		var network net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) && network.Timeout() {
			a.State = "timeout"
		}
	}
	if a.RequestID == "" {
		a.RequestID = requestID
	}
	if a.imageCall() {
		if detail := imageErrorDetail(x.body.String()); detail != "" {
			a.Failure += " · " + detail
		}
	} else {
		a.ResponseBody = x.body.String()
	}
	if a.HTTPStatus >= 300 && len(a.ResponseBody) > 1<<20 {
		a.ResponseBody = a.ResponseBody[:1<<20]
		a.Truncated = true
	}
	if key != "" {
		for _, v := range []*string{&a.RequestID, &a.Endpoint, &a.RequestBody, &a.ResponseBody, &a.Failure} {
			*v = strings.ReplaceAll(*v, key, "[REDACTED]")
		}
	}
	if ids := []rune(a.RequestID); len(ids) > 255 {
		a.RequestID = string(ids[:255])
	}
	store, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if err := x.save(store, a); err != nil {
		slog.WarnContext(store, "写入模型访问记录失败", "run_key", a.RunKey, "round", a.Round, "err", err)
	}
}

var imageErrorPrivate = regexp.MustCompile(`(?i)https?://\S+|data:image/\S+|[a-z0-9+/]{128,}={0,2}`)

// Only retain diagnostic fields. The rest of an error response may still contain images.
func imageErrorDetail(body string) string {
	var reply struct {
		Error struct{ Code, Param, Message string }
	}
	if body == "" || json.Unmarshal([]byte(body), &reply) != nil {
		return ""
	}
	e := reply.Error
	detail := strings.TrimSpace(strings.Join([]string{e.Code, e.Param, e.Message}, " "))
	return imageErrorPrivate.ReplaceAllString(detail, "[REDACTED]")
}
