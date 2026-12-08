package oaedit

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
			err := NewClient(upstream.URL, "test-key", "test-model", upstream.Client()).Stream(t.Context(), "system", "user", func(s string) error {
				_, err := io.WriteString(&result, s)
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
	err := NewClient(upstream.URL, "test-key", "test-model", upstream.Client()).Stream(ctx, "", "", func(string) error {
		cancel()
		return nil
	})
	if err == nil {
		t.Fatal("expected cancellation")
	}
	<-cancelled
}
