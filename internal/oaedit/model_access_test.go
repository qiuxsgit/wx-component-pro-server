package oaedit

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAccessCapturesProviderExchange(t *testing.T) {
	const delta = "data: {\"id\":\"req-1\",\"choices\":[{\"delta\":{\"reasoning_content\":\"核对\",\"content\":\"正文\"}}]}\n\n"
	for _, tc := range []struct {
		name        string
		status      int
		body, state string
	}{
		{"complete", 200, delta + "data: [DONE]\n\n", "success"},
		{"interrupted", 200, delta, "failed"},
		{"invalid", 200, "data: {\n", "failed"},
		{"rejected", 429, `{"error":"rate limited secret-key"}`, "failed"},
		{"cancel", 200, delta, "canceled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			var got []ModelAccess
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx = WithModelAccess(ctx, ModelAccess{RunKey: "run-1"}, func(store context.Context, a ModelAccess) error {
				if store.Err() != nil {
					t.Error("cancellation lost record")
				}
				got = append(got, a)
				return errors.New("storage unavailable")
			})
			_, err := NewClient(srv.URL, "secret-key", "m", srv.Client()).StreamUsage(ctx, "系统", "输入", UsageOptions{IncludeUsage: true, ClientRequestID: "client-1"}, func(ModelDelta) error {
				if tc.name == "cancel" {
					cancel()
					return ctx.Err()
				}
				return nil
			})
			if (err == nil) != (tc.state == "success") || len(got) != 1 {
				t.Fatalf("err=%v, records=%d", err, len(got))
			}
			a := got[0]
			if a.RunKey != "run-1" || a.State != tc.state || a.HTTPStatus != tc.status || a.ClientRequestID != "client-1" || a.ResponseBody != strings.ReplaceAll(tc.body, "secret-key", "[REDACTED]") || !strings.Contains(a.RequestBody, "系统") || !strings.Contains(a.RequestBody, `"include_usage":true`) || strings.Contains(a.RequestBody, "secret-key") || (tc.name == "complete" && a.RequestID != "req-1") {
				t.Fatalf("unexpected exchange %+v", a)
			}
		})
	}
}

func TestImageAccess(t *testing.T) {
	const reply = `{"error":{"code":"invalid"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Request-Id", "image-req")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	var logs []ModelAccess
	ctx := WithModelAccess(t.Context(), ModelAccess{RunKey: "image-7"}, func(_ context.Context, a ModelAccess) error { logs = append(logs, a); return nil })
	_, _ = Generate(ctx, SelectedImageModel{Adapter: "openai", Model: "image", Key: "secret", Endpoint: srv.URL, HTTPClient: srv.Client(), Spec: ImageSpec{Width: 2, Height: 3, Quality: "medium"}, Meter: ImageToken}, "图")
	client := NewToAPIsImageClient(srv.URL, "secret", srv.Client())
	_, _ = client.Submit(ctx, ToAPIsImageRequest{Prompt: "图"})
	_, _ = client.Query(ctx, "task-1")
	if len(logs) != 3 || !strings.Contains(logs[0].RequestBody, "2x3") || !strings.Contains(logs[1].RequestBody, "图") || logs[2].Method != "GET" || !strings.HasSuffix(logs[2].Endpoint, "/task-1") {
		t.Fatalf("wrong image requests %+v", logs)
	}
	for _, a := range logs {
		if a.State != "failed" || a.RequestID != "image-req" || a.ResponseBody != reply {
			t.Errorf("wrong image response %+v", a)
		}
	}
}

func TestAccessTransportFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	srv.Close()
	var log ModelAccess
	ctx := WithModelAccess(t.Context(), ModelAccess{}, func(_ context.Context, a ModelAccess) error { log = a; return nil })
	err := NewClient(srv.URL+"?token=hidden", "secret-key", "m", srv.Client()).Stream(ctx, "x", "y", nil)
	if err == nil || strings.Contains(err.Error(), "dial") || log.State != "failed" || !strings.Contains(log.Failure, "dial") || strings.Contains(log.Failure+log.Endpoint, "hidden") {
		t.Fatalf("provider err=%v log=%+v", err, log)
	}
}

func TestAccessLimitAndTimeout(t *testing.T) {
	var got ModelAccess
	ctx := WithModelAccess(t.Context(), ModelAccess{}, func(_ context.Context, a ModelAccess) error { got = a; return nil })
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://provider.example/test", nil)
	x := beginExchange(req, nil)
	body := strings.Repeat("x", maxAccessBody+1)
	res := &http.Response{Body: io.NopCloser(strings.NewReader(body)), StatusCode: 200}
	x.capture(res)
	if n, err := io.Copy(io.Discard, res.Body); err != nil || n != int64(len(body)) {
		t.Fatalf("read %d: %v", n, err)
	}
	x.finish(ctx, "", "", context.DeadlineExceeded)
	if got.State != "timeout" || !got.Truncated || len(got.ResponseBody) != maxAccessBody {
		t.Fatalf("state=%s truncated=%v", got.State, got.Truncated)
	}
}

func TestImageJobAccessKeepsRequestWithoutImageResult(t *testing.T) {
	var got ModelAccess
	ctx := WithModelAccess(t.Context(), ModelAccess{Operation: "generate_cover"}, func(_ context.Context, a ModelAccess) error { got = a; return nil })
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://example.com/images/generations", nil)
	ex := beginExchange(req, []byte(`{"prompt":"private"}`))
	resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"url":"https://files.example/p?token=secret"}`))}
	ex.capture(resp)
	_, _ = io.Copy(io.Discard, resp.Body)
	ex.finish(ctx, "", "req", nil)
	if got.HTTPStatus != 200 || got.RequestID != "req" || got.RequestBody != `{"prompt":"private"}` || got.ResponseBody != "" {
		t.Error("expected the image request but no signed result")
	}
}

func TestImageJobRejectionDetail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Tt-Logid", "ark-req")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"code":"InvalidParameter","message":"unsupported mode api-secret https://example.org/img?sig=private","param":"mode"},"data":[{"b64_json":"private"}]}`)
	}))
	defer srv.Close()
	var got ModelAccess
	ctx := WithModelAccess(t.Context(), ModelAccess{Operation: "generate_image"}, func(_ context.Context, a ModelAccess) error { got = a; return nil })
	model := SelectedImageModel{Adapter: "seedream", Model: "flash", Key: "api-secret", Endpoint: srv.URL, HTTPClient: srv.Client(), Spec: ImageSpec{Width: 1536, Height: 1024}, Meter: ImageCount}
	_, err := Generate(ctx, model, "画一张插画")
	if !errors.Is(err, ErrImageRejected) || got.HTTPStatus != 400 || got.RequestID != "ark-req" || got.State != "failed" {
		t.Fatalf("unexpected rejection: %v %+v", err, got)
	}
	if !strings.Contains(got.RequestBody, "画一张插画") || !strings.Contains(got.RequestBody, "1536x1024") ||
		!strings.Contains(got.Failure, "InvalidParameter") || !strings.Contains(got.Failure, "unsupported mode") {
		t.Fatalf("missing request or error: %+v", got)
	}
	if got.ResponseBody != "" || strings.Contains(got.Failure+got.RequestBody, "private") || strings.Contains(got.Failure+got.RequestBody, "api-secret") {
		t.Error("image data, signed URL or key logged")
	}
}
