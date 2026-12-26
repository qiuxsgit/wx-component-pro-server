package wxopen

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestOpenAccountWire(t *testing.T) {
	const success = `{"errcode":0,"open_appid":"wxX"}`
	const unbound = `{"errcode":89002}`
	for _, tc := range []struct {
		action, response, wantID string
		wantCode                 int
		malformed                bool
	}{
		{"get", success, "wxX", 0, false},
		{"create", success, "wxX", 0, false},
		{"bind", `{"errcode":0}`, "", 0, false},
		{"unbind", `{"errcode":0}`, "", 0, false},
		{"get", unbound, "", 0, false},
		{"create", unbound, "", 89002, false},
		{"bind", unbound, "", 89002, false},
		{"unbind", unbound, "", 89002, false},
		{"get", `{"errcode":40014,"errmsg":"secret"}`, "", 40014, false},
		{"get", `{"errcode":0}`, "", 0, true},
		{"create", `{"errcode":0,"open_appid":""}`, "", 0, true},
		{"bind", `{}`, "", 0, true},
		{"unbind", `null`, "", 0, true},
	} {
		t.Run(tc.action, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" || r.URL.Path != "/cgi-bin/open/"+tc.action || r.URL.RawQuery != "access_token=secret" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				want := map[string]string{"appid": "wxA"}
				if tc.action == "bind" || tc.action == "unbind" {
					want["open_appid"] = "wxX"
				}
				if !maps.Equal(body, want) {
					t.Errorf("body = %v, want %v", body, want)
				}
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			client := NewClient(WithBaseURL(server.URL))
			var id string
			var err error
			switch tc.action {
			case "get":
				id, err = client.GetOpenAccount(t.Context(), "secret", "wxA")
			case "create":
				id, err = client.CreateOpenAccount(t.Context(), "secret", "wxA")
			case "bind":
				err = client.BindOpenAccount(t.Context(), "secret", "wxA", "wxX")
			case "unbind":
				err = client.UnbindOpenAccount(t.Context(), "secret", "wxA", "wxX")
			}
			if calls.Load() != 1 || id != tc.wantID {
				t.Fatalf("calls = %d, ID = %q", calls.Load(), id)
			}
			var api *APIError
			switch {
			case tc.wantCode != 0:
				if !errors.As(err, &api) || api.ErrCode != tc.wantCode || strings.Contains(err.Error(), "secret") {
					t.Fatalf("unexpected API error: %v", err)
				}
			case tc.malformed:
				if err == nil || errors.As(err, &api) {
					t.Fatalf("expected malformed response error, got %v", err)
				}
			case err != nil:
				t.Fatal(err)
			}
		})
	}
}

func TestOpenAccountDoesNotReplayWrite(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	client := NewClient(WithBaseURL(server.URL))
	if _, err := client.CreateOpenAccount(t.Context(), "secret", "wxA"); err == nil || calls.Load() != 1 {
		t.Fatalf("calls = %d, err = %v", calls.Load(), err)
	}
}
