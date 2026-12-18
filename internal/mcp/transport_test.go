package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

type authFunc func(context.Context, string) (TokenIdentity, error)

func (f authFunc) Authenticate(ctx context.Context, token string) (TokenIdentity, error) {
	return f(ctx, token)
}

func TestMCPTransport(t *testing.T) {
	makeRequest := func(h http.Handler, method, body string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://platform.example/mcp", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		for _, header := range headers {
			r.Header.Add("Authorization", header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	calls, authCalls := 0, 0
	var revoked bool
	description := "配置一"
	h := NewServer(ToolsDependencies{
		PublicOrigin: func(context.Context) (string, error) { return "https://platform.example", nil },
		Tokens: authFunc(func(_ context.Context, token string) (TokenIdentity, error) {
			authCalls++
			mask, err := strconv.ParseUint(token, 10, 32)
			if err != nil || revoked {
				return TokenIdentity{}, ErrUnauthenticated
			}
			return TokenIdentity{TokenID: "1", OwnerID: 2, Permissions: uint32(mask)}, nil
		}), descriptions: func(context.Context) (map[string]string, error) {
			return map[string]string{"fixture": description}, nil
		}, tools: []toolDefinition{
			{name: "read_fixture", descriptionKey: "fixture", permission: MCPReadPermission, run: func(context.Context, json.RawMessage, writeAudit) (any, error) { return nil, nil }},
			{name: "write_fixture", descriptionKey: "fixture", permission: MCPWritePermission, run: func(_ context.Context, _ json.RawMessage, audit writeAudit) (any, error) {
				calls++
				return nil, audit(nil, 42)
			}},
			{name: "delete_fixture", descriptionKey: "fixture", permission: MCPDeletePermission, run: func(context.Context, json.RawMessage, writeAudit) (any, error) { return nil, nil }},
		}, audit: func(_ context.Context, _ SQLExecutor, event callRecord) error {
			if event.TokenID != "1" || event.ActorID != 2 {
				t.Error("unexpected audit identity")
			}
			return nil
		}})
	for _, headers := range [][]string{nil, {"Basic 1"}, {"Bearer 1", "Bearer 2"}, {"Bearer missing"}, {"Bearer 8"}} {
		w := makeRequest(h, http.MethodPost, list, headers...)
		if w.Code != 401 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("invalid bearer: %d", w.Code)
		}
	}
	for mask := uint32(0); mask <= 7; mask++ {
		description = fmt.Sprintf("新版配置%d", mask)
		w := makeRequest(h, http.MethodPost, list, fmt.Sprintf("Bearer %d", mask))
		if w.Code != 200 {
			t.Fatalf("list mask %d: %d %s", mask, w.Code, w.Body)
		}
		var out struct {
			Result struct {
				Tools []struct{ Name, Description string }
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, item := range out.Result.Tools {
			if item.Description != description {
				t.Fatalf("unexpected tool description %q", item.Description)
			}
			got[item.Name] = true
		}
		for name, bit := range map[string]uint32{"read_fixture": 1, "write_fixture": 2, "delete_fixture": 4} {
			if got[name] != (mask&bit != 0) {
				t.Fatalf("mask %d disclosed wrong tools: %v", mask, got)
			}
		}
	}
	const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_fixture","arguments":{}}}`
	w := makeRequest(h, http.MethodPost, call, "Bearer 1")
	if !strings.Contains(w.Body.String(), "FORBIDDEN") || calls != 0 {
		t.Fatalf("disallowed call: %s, calls=%d", w.Body, calls)
	}
	w = makeRequest(h, http.MethodPost, call, "Bearer 2")
	if !strings.Contains(w.Body.String(), "SUCCESS") || calls != 1 {
		t.Fatalf("allowed call: %s, calls=%d", w.Body, calls)
	}
	revoked = true
	if w := makeRequest(h, http.MethodPost, list, "Bearer 2"); w.Code != 401 {
		t.Fatal("revoked token was accepted")
	}
	before := authCalls
	r := httptest.NewRequest(http.MethodOptions, "https://platform.example/mcp", nil)
	r.Header.Set("Origin", "https://platform.example")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "https://platform.example" || authCalls != before {
		t.Fatal("bad same-origin preflight")
	}
	r = httptest.NewRequest(http.MethodPost, "https://platform.example/mcp", strings.NewReader(list))
	r.Header.Set("Origin", "https://other.example")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || authCalls != before {
		t.Fatal("foreign Origin reached authentication")
	}
}
