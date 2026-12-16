package oaedit

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type toAPIsRoundTripFunc func(*http.Request) (*http.Response, error)

func (f toAPIsRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestToAPIsImageSubmitAndQuery(t *testing.T) {
	var submitted map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("unexpected authorization header %q", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/images/generations":
			if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
				t.Fatalf("decode submit request: %v", err)
			}
			_, _ = io.WriteString(w, `{"id":"tsk_img_test","object":"generation.task","status":"pending","model":"gpt-image-2","created_at":1796972559}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/images/generations/tsk_img_test":
			_, _ = io.WriteString(w, `{"id":"tsk_img_test","object":"generation.task","status":"completed","model":"gpt-image-2","created_at":1796972559,"finished_at":1796972659,"completed_at":1796972660,"expires_at":1796976259,"result":{"data":[{"url":"https://images.example.com/result.png"}]},"billing":{"status":"settled","credits":"3","cost_usd":"0.015"},"usage":{"charge_type":"per_request","requests":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	client := NewToAPIsImageClient(srv.URL+"/v1", "test-key", srv.Client(), "https://example.com/callback/toapis")
	task, err := client.Submit(t.Context(), ToAPIsImageRequest{Model: "gpt-image-2", Prompt: "A shopfront", N: 1})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if task.ID != "tsk_img_test" || task.State != "pending" || task.CreatedAt != 1796972559 {
		t.Fatalf("unexpected submitted task: %+v", task)
	}
	if submitted["model"] != "gpt-image-2" || submitted["prompt"] != "A shopfront" || submitted["n"] != float64(1) || submitted["callback_url"] != "https://example.com/callback/toapis" {
		t.Fatalf("unexpected submit payload: %#v", submitted)
	}
	if _, ok := submitted["size"]; ok {
		t.Fatal("ToAPIs payload must not contain synchronous size")
	}
	if _, ok := submitted["output_format"]; ok {
		t.Fatal("ToAPIs payload must not contain synchronous output_format")
	}

	task, err = client.Query(t.Context(), "tsk_img_test")
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if task.State != "completed" || task.ResultURL != "https://images.example.com/result.png" || task.BillingStatus != "settled" || task.Credits != "3" || task.CostUSD != "0.015" {
		t.Fatalf("unexpected queried task: %+v", task)
	}
	if string(task.Usage) != `{"charge_type":"per_request","requests":1}` {
		t.Fatalf("unexpected usage %s", task.Usage)
	}
}

func TestToAPIsImageDoesNotSendCallbackWithoutValidHTTPSURL(t *testing.T) {
	var submitted map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
			t.Fatalf("decode submit request: %v", err)
		}
		_, _ = io.WriteString(w, `{"id":"tsk_img_test","status":"pending"}`)
	}))
	t.Cleanup(srv.Close)

	client := NewToAPIsImageClient(srv.URL+"/v1", "test-key", srv.Client(), "http://example.com/callback/toapis")
	if _, err := client.Submit(t.Context(), ToAPIsImageRequest{Model: "gpt-image-2", Prompt: "test", N: 1}); err != nil {
		t.Fatalf("submit: %v", err)
	}
	if _, ok := submitted["callback_url"]; ok {
		t.Fatal("invalid callback URL must be omitted")
	}
}

func TestToAPIsImageSubmissionErrorsClassifyUncertainty(t *testing.T) {
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		want       error
		wantStatus int
	}{
		{
			name: "structured rejection",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"code":"invalid_prompt","message":"do not expose this"}}`)
			},
			want:       ErrToAPIsSubmissionRejected,
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "server failure",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `upstream failure`)
			},
			want:       ErrToAPIsSubmissionUnknown,
			wantStatus: http.StatusBadGateway,
		},
		{
			name: "accepted without ID",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"status":"pending"}`)
			},
			want:       ErrToAPIsSubmissionUnknown,
			wantStatus: http.StatusOK,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			t.Cleanup(srv.Close)
			client := NewToAPIsImageClient(srv.URL+"/v1", "test-key", srv.Client())
			_, err := client.Submit(t.Context(), ToAPIsImageRequest{Model: "gpt-image-2", Prompt: "test", N: 1})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error %v does not classify as %v", err, tc.want)
			}
			var submitErr *ToAPIsSubmissionError
			if !errors.As(err, &submitErr) || submitErr.StatusCode != tc.wantStatus {
				t.Fatalf("unexpected submission error %T %+v", err, err)
			}
		})
	}
}

func TestToAPIsImageRejectsTaskIDMismatchAndUnknownStateIsNonTerminal(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "mismatch", body: `{"id":"other","status":"completed"}`, want: "mismatch"},
		{name: "unknown state", body: `{"id":"tsk_img_test","status":"queued"}`, want: "queued"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			client := NewToAPIsImageClient(srv.URL+"/v1", "test-key", srv.Client())
			task, err := client.Query(t.Context(), "tsk_img_test")
			if tc.name == "mismatch" {
				if err == nil || !strings.Contains(err.Error(), "task ID") {
					t.Fatalf("expected task ID mismatch, got task=%+v err=%v", task, err)
				}
				return
			}
			if err != nil || task.State != tc.want {
				t.Fatalf("unexpected unknown state result task=%+v err=%v", task, err)
			}
		})
	}
}

func TestToAPIsImageDoesNotFollowRedirectOrSendDownloadCredentials(t *testing.T) {
	redirected := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirected" {
			redirected = true
		}
		w.Header().Set("Location", "/redirected")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	client := NewToAPIsImageClient(srv.URL+"/v1", "test-key", srv.Client())
	if _, err := client.Submit(t.Context(), ToAPIsImageRequest{Model: "gpt-image-2", Prompt: "test", N: 1}); err == nil {
		t.Fatal("redirect response should fail")
	}
	if redirected {
		t.Fatal("ToAPIs API client followed redirect")
	}

	client.downloadClient = &http.Client{Transport: toAPIsRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("download unexpectedly sent authorization: %q", r.Header.Get("Authorization"))
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(validPNG(t)))}, nil
	})}
	if _, err := client.Download(t.Context(), "https://images.example.com/result.png"); err != nil {
		t.Fatalf("download: %v", err)
	}
}

func TestToAPIsImageDownloadValidatesFormatAndSize(t *testing.T) {
	valid := validPNG(t)
	tests := []struct {
		name string
		body []byte
		code int
	}{
		{name: "valid png", body: valid, code: http.StatusOK},
		{name: "too large", body: bytes.Repeat([]byte("x"), 10<<20+1), code: http.StatusOK},
		{name: "invalid image", body: []byte("not an image"), code: http.StatusOK},
		{name: "upstream error", body: valid, code: http.StatusNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := NewToAPIsImageClient("https://api.example.com/v1", "test-key", nil)
			client.downloadClient = &http.Client{Transport: toAPIsRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(bytes.NewReader(tc.body))}, nil
			})}
			got, err := client.Download(t.Context(), "https://images.example.com/result.png")
			if tc.name == "valid png" {
				if err != nil || !bytes.Equal(got, valid) {
					t.Fatalf("valid download got %d bytes err=%v", len(got), err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected download failure, got %d bytes", len(got))
			}
		})
	}
}

func TestToAPIsImageDownloadUsesIndependentPublicClient(t *testing.T) {
	callerUsed := false
	caller := &http.Client{Transport: toAPIsRoundTripFunc(func(*http.Request) (*http.Response, error) {
		callerUsed = true
		return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("caller transport"))}, nil
	})}
	client := NewToAPIsImageClient("https://api.example.com/v1", "test-key", caller)
	_, err := client.Download(t.Context(), "https://127.0.0.1/result.png")
	if err == nil {
		t.Fatal("download through a private address should fail")
	}
	if callerUsed {
		t.Fatal("download used the caller API transport")
	}
}

func TestToAPIsImageDownloadRejectsOversizedPixelsAndMalformedRaster(t *testing.T) {
	tests := []struct {
		name string
		body []byte
	}{
		{name: "too many pixels", body: oversizedPNGHeader(10_000, 4_001)},
		{name: "malformed raster", body: malformedPNG()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			client := NewToAPIsImageClient("https://api.example.com/v1", "test-key", nil)
			client.downloadClient = &http.Client{Transport: toAPIsRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(tc.body))}, nil
			})}
			if _, err := client.Download(t.Context(), "https://images.example.com/result.png"); err == nil {
				t.Fatal("expected invalid image download to fail")
			}
		})
	}
}

func oversizedPNGHeader(width, height uint32) []byte {
	body := make([]byte, 33)
	copy(body, []byte{137, 80, 78, 71, 13, 10, 26, 10})
	binary.BigEndian.PutUint32(body[8:12], 13)
	copy(body[12:16], []byte("IHDR"))
	binary.BigEndian.PutUint32(body[16:20], width)
	binary.BigEndian.PutUint32(body[20:24], height)
	body[24] = 8
	body[25] = 2
	binary.BigEndian.PutUint32(body[29:33], crc32.ChecksumIEEE(body[12:29]))
	return body
}

func malformedPNG() []byte {
	body := oversizedPNGHeader(2, 3)
	body = append(body, 0, 0, 0, 0, 'I', 'D', 'A', 'T')
	body = append(body, 0, 0, 0, 0, 'I', 'E', 'N', 'D')
	return body
}

func validPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
