package oaedit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStreamUsageSeparatesReasoningAndContent(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `data: {"choices":[{"delta":{"reasoning_content":"核对","content":""}}]}

data: {"choices":[{"delta":{"content":"\n"}}]}

data: {"choices":[{"delta":{"reasoning_content":"时间","content":"正文"}}]}

data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":8}}

data: [DONE]

`)
	}))
	defer upstream.Close()
	var got []ModelDelta
	result, err := NewClient(upstream.URL, "test-key", "test-model", upstream.Client()).StreamUsage(t.Context(), "system", "user",
		UsageOptions{IncludeUsage: true}, func(delta ModelDelta) error {
			got = append(got, delta)
			return nil
		})
	want := []ModelDelta{{Reasoning: "核对"}, {Content: "\n"}, {Reasoning: "时间", Content: "正文"}}
	if err != nil || !slices.Equal(got, want) || result.Usage == nil || result.Usage.Output != 8 {
		t.Fatalf("got deltas %+v, usage %+v, err %v", got, result.Usage, err)
	}
}

func TestModelStream(t *testing.T) {
	for _, tc := range []struct{ name, stream, want string }{
		{"complete", "data: {\"choices\":[{\"delta\":{\"content\":\"手冲\"}}]}\r\n\r\ndata: [DONE]\n\n", "手冲"},
		{"truncated", "data: {\"choices\":[{\"delta\":{\"content\":\"正文\"}}]}\n\n", ""},
		{"provider error", "data: {\"error\":{\"message\":\"private model response\"}}\n\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer test-key" {
					t.Error("model request has incorrect method or authentication")
				}
				for _, b := range []byte(tc.stream) {
					_, _ = w.Write([]byte{b})
					w.(http.Flusher).Flush()
				}
			}))
			defer upstream.Close()
			var result strings.Builder
			err := NewClient(upstream.URL, "test-key", "test-model", upstream.Client()).Stream(t.Context(), "system", "user", func(delta ModelDelta) error {
				_, err := io.WriteString(&result, delta.Content)
				return err
			})
			if tc.want != "" && (err != nil || result.String() != tc.want) {
				t.Fatalf("got %q, %v", result.String(), err)
			}
			if tc.want == "" && (err == nil || strings.Contains(err.Error(), "private model response")) {
				t.Fatalf("want generic stream failure, got %v", err)
			}
		})
	}
}

func TestModelStreamCancelsUpstream(t *testing.T) {
	cancelled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"AI\"}}]}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(cancelled)
	}))
	defer upstream.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := NewClient(upstream.URL, "test-key", "test-model", upstream.Client()).Stream(ctx, "", "", func(ModelDelta) error {
		cancel()
		return nil
	})
	if err == nil {
		t.Fatal("expected cancellation")
	}
	<-cancelled
}

func TestStreamUsage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		usage    string
		complete bool
		want     *TokenUsage
	}{
		{"OpenAI cached", `{"prompt_tokens":100,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":75}}`, true, &TokenUsage{InputHit: 75, InputMiss: 25, Output: 8}},
		{"DeepSeek cached", `{"prompt_tokens":100,"completion_tokens":8,"prompt_cache_hit_tokens":75,"prompt_cache_miss_tokens":25}`, true, &TokenUsage{InputHit: 75, InputMiss: 25, Output: 8}},
		{"total input", `{"prompt_tokens":100,"completion_tokens":8}`, true, &TokenUsage{InputMiss: 100, Output: 8, CacheUnknown: true}},
		{"zero", `{"prompt_tokens":0,"completion_tokens":0}`, true, &TokenUsage{}},
		{"missing output", `{"prompt_tokens":10}`, true, nil},
		{"no usage", `null`, true, nil},
		{"inconsistent", `{"prompt_tokens":10,"completion_tokens":8,"prompt_cache_hit_tokens":8,"prompt_cache_miss_tokens":8}`, true, nil},
		{"out of bounds", `{"prompt_tokens":10,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":30}}`, true, nil},
		{"usage before disconnect", `{"prompt_tokens":10,"completion_tokens":8}`, false, &TokenUsage{InputMiss: 10, Output: 8, CacheUnknown: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var payload struct {
					MaxCompletion int `json:"max_completion_tokens"`
					StreamOptions struct {
						IncludeUsage bool `json:"include_usage"`
					} `json:"stream_options"`
				}
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || payload.MaxCompletion != 0 || !payload.StreamOptions.IncludeUsage {
					t.Errorf("unexpected billable request: %+v, %v", payload, err)
				}
				w.Header().Set("X-Request-ID", "upstream-id")
				_, _ = io.WriteString(w, `data: {"choices":[],"usage":`+tc.usage+"}\n\n")
				if tc.complete {
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				}
			}))
			defer upstream.Close()
			client := NewClient(upstream.URL, "test-key", "test-model", upstream.Client())
			result, err := client.StreamUsage(t.Context(), "system", "user", UsageOptions{IncludeUsage: true}, func(ModelDelta) error { return nil })
			if (err == nil) != tc.complete || !result.Started || result.RequestID != "upstream-id" {
				t.Fatalf("unexpected result: %+v, %v", result, err)
			}
			if (result.Usage == nil) != (tc.want == nil) || result.Usage != nil && *result.Usage != *tc.want {
				t.Fatalf("usage = %+v, want %+v", result.Usage, tc.want)
			}
		})
	}
}

func TestUncappedUsageKeepsLegacyRequestOptions(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		var payload map[string]json.RawMessage
		if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload["max_tokens"] != nil || payload["max_completion_tokens"] != nil {
			t.Error("tracking alone must not limit the output")
		}
		if payload["stream_options"] != nil {
			t.Error("tracking alone must preserve the existing provider request options")
		}
		_, _ = io.WriteString(w, "data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":8,\"completion_tokens_details\":{\"reasoning_tokens\":0}}}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	client := NewClient(upstream.URL, "test-key", "test-model", upstream.Client())
	result, err := client.StreamUsage(t.Context(), "system", "user", UsageOptions{}, func(ModelDelta) error { return nil })
	if err != nil || calls.Load() != 1 || result.Usage == nil || result.Usage.Reasoning == nil || *result.Usage.Reasoning != 0 {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls.Load(), err)
	}
}

func TestStreamUsageConnectionFailureBeforeSend(t *testing.T) {
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("test connection refused")
		},
	}}
	result, err := NewClient("https://provider.example", "test-key", "test-model", client).
		StreamUsage(t.Context(), "system", "user", UsageOptions{IncludeUsage: true}, func(ModelDelta) error { return nil })
	if err == nil || result.Started || result.Usage != nil {
		t.Fatalf("unsent request: %+v, %v", result, err)
	}
}

func TestPaidAgentProbeUsesLimitedOutput(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			MaxTokens int `json:"max_tokens"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.MaxTokens != 256 || len(payload.Messages) != 2 || payload.Messages[1].Content != "operator input" {
			t.Error("unexpected test input", payload)
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"model body\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	probe := AgentProbe{client: NewClient(upstream.URL, "key", "model", upstream.Client()), prompt: "configured"}
	n, _, err := probe.Run(t.Context(), "operator input")
	if err != nil || n != 10 {
		t.Fatalf("probe %v %d", err, n)
	}
}
