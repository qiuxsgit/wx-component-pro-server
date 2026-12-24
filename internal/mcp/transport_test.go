package mcp

import (
	"context"
	"encoding/json"

	"net/http"
	"net/http/httptest"
	"slices"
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
	grants := map[string][]string{
		"empty": {}, "read": {readAI}, "write": {writeAI}, "delete": {deleteAI}, "read-write": {readAI, writeAI},
		"read-delete": {readAI, deleteAI}, "write-delete": {writeAI, deleteAI}, "all": {readAI, writeAI, deleteAI},
	}
	h := NewServer(ToolsDependencies{
		PublicOrigin: func(context.Context) (string, error) { return "https://platform.example", nil },
		Tokens: authFunc(func(_ context.Context, token string) (TokenIdentity, error) {
			authCalls++
			keys, ok := grants[token]
			if !ok || revoked {
				return TokenIdentity{}, ErrUnauthenticated
			}
			return TokenIdentity{TokenID: "1", OwnerID: 2, Permissions: keys}, nil
		}), descriptions: func(context.Context, []string) (map[string]string, error) {
			return map[string]string{"fixture": description}, nil
		}, tools: []toolDefinition{
			{name: "read_fixture", descriptionKey: "fixture", permission: readAI, run: func(context.Context, json.RawMessage, writeAudit) (any, error) { return nil, nil }},
			{name: "write_fixture", descriptionKey: "fixture", permission: writeAI, run: func(_ context.Context, _ json.RawMessage, audit writeAudit) (any, error) {
				calls++
				return nil, audit(nil, 42)
			}},
			{name: "delete_fixture", descriptionKey: "fixture", permission: deleteAI, run: func(context.Context, json.RawMessage, writeAudit) (any, error) { return nil, nil }},
		}, audit: func(_ context.Context, _ SQLExecutor, event callRecord) error {
			if event.TokenID != "1" || event.ActorID != 2 {
				t.Error("unexpected audit identity")
			}
			return nil
		}})
	for _, headers := range [][]string{nil, {"Basic 1"}, {"Bearer read", "Bearer write"}, {"Bearer missing"}, {"Bearer 8"}} {
		w := makeRequest(h, http.MethodPost, list, headers...)
		if w.Code != 401 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("invalid bearer: %d", w.Code)
		}
	}
	for token, keys := range grants {
		description = "新版配置" + token
		w := makeRequest(h, http.MethodPost, list, "Bearer "+token)
		if w.Code != 200 {
			t.Fatalf("list %s: %d %s", token, w.Code, w.Body)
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
		for name, key := range map[string]string{"read_fixture": readAI, "write_fixture": writeAI, "delete_fixture": deleteAI} {
			if got[name] != slices.Contains(keys, key) {
				t.Fatalf("grant %s disclosed wrong tools: %v", token, got)
			}
		}
	}
	const call = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"write_fixture","arguments":{}}}`
	w := makeRequest(h, http.MethodPost, call, "Bearer read")
	if !strings.Contains(w.Body.String(), "FORBIDDEN") || calls != 0 {
		t.Fatalf("disallowed call: %s, calls=%d", w.Body, calls)
	}
	w = makeRequest(h, http.MethodPost, call, "Bearer write")
	if !strings.Contains(w.Body.String(), "SUCCESS") || calls != 1 {
		t.Fatalf("allowed call: %s, calls=%d", w.Body, calls)
	}
	revoked = true
	if w := makeRequest(h, http.MethodPost, list, "Bearer write"); w.Code != 401 {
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

func TestPlatformEmptyPermissionSkipsDescriptions(t *testing.T) {
	h := NewServer(ToolsDependencies{
		PublicOrigin: func(context.Context) (string, error) { return "https://platform.example", nil },
		Tokens:       authFunc(func(context.Context, string) (TokenIdentity, error) { return TokenIdentity{}, nil }),
		descriptions: func(context.Context, []string) (map[string]string, error) {
			t.Error("loaded descriptions without permission")
			return nil, nil
		},
	})
	r := httptest.NewRequest("POST", "https://platform.example/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Authorization", "Bearer test")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"tools":[]`) {
		t.Fatal(w.Body)
	}
}
