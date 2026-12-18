package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPInitializeBehindLoopbackProxy(t *testing.T) {
	const public = "https://platform.example:8443"
	backend := httptest.NewServer(NewServer(ToolsDependencies{Tokens: authFunc(func(context.Context, string) (TokenIdentity, error) {
		return TokenIdentity{TokenID: "1", OwnerID: 2}, nil
	}), PublicOrigin: func(context.Context) (string, error) { return public, nil }}))
	t.Cleanup(backend.Close)
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(httputil.NewSingleHostReverseProxy(target))
	t.Cleanup(proxy.Close)

	for _, tc := range []struct {
		host, origin string
		status       int
	}{
		{"platform.example:8443", "", http.StatusOK},
		{"platform.example:8443", public, http.StatusOK},
		{"platform.example:8443", "http://platform.example:8443", http.StatusForbidden},
		{"platform.example:8443", "https://platform.example", http.StatusForbidden},
		{"untrusted.example", "", http.StatusForbidden},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, proxy.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tc.host
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := proxy.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(resp.Body)
		closeErr := resp.Body.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("read/close: %v/%v", readErr, closeErr)
		}
		if resp.StatusCode != tc.status || tc.status == http.StatusOK && !strings.Contains(string(body), "serverInfo") {
			t.Errorf("Host %q Origin %q: status %d, body %s; want %d", tc.host, tc.origin, resp.StatusCode, body, tc.status)
		}
	}
}

func TestMCPToolTextFallback(t *testing.T) {
	for _, code := range []string{"SUCCESS", "VERSION_CONFLICT"} {
		result := toolResult(code, "fixture", nil)
		if len(result.Content) != 1 {
			t.Fatalf("%s: missing text content", code)
		}
		text, ok := result.Content[0].(*sdk.TextContent)
		if !ok {
			t.Fatalf("%s: unexpected content type %T", code, result.Content[0])
		}
		wire, err := json.Marshal(result.StructuredContent)
		if err != nil || text.Text != string(wire) || result.IsError != (code != "SUCCESS") {
			t.Fatalf("%s: inconsistent text and structured results", code)
		}
	}
}

func TestPlatformMCPFollowsSystemSetting(t *testing.T) {
	origin := "https://admin.example"
	var readErr error
	h := NewServer(ToolsDependencies{PublicOrigin: func(context.Context) (string, error) { return origin, readErr }})
	check := func(target, source string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodOptions, target+"/mcp", nil)
		r.Header.Set("Origin", source)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || (want == 204 && w.Header().Get("Access-Control-Allow-Origin") != source) {
			t.Fatalf("target=%s source=%s got %d want %d", target, source, w.Code, want)
		}
	}
	const old = "https://admin.example"
	const next = "https://new.example:9443"
	check(old, old, 204)
	origin = next
	check(old, old, 403)
	check(next, old, 403)
	check(next, next, 204)
	readErr = io.ErrUnexpectedEOF
	check(next, next, 503)
	readErr = nil
	for _, bad := range []string{"", "https://new.example:9443/path", "https://bad:port"} {
		origin = bad
		check(next, next, 503)
	}
}
