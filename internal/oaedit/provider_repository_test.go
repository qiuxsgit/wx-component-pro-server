package oaedit

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestProviderModels(t *testing.T) {
	var redirects atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirects.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(other.Close)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer synthetic-model-key" {
			t.Error("catalog did not use the provider's credentials")
		}
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"one","display_name":"First","name":"Ignored"},{"id":"two","name":"Second"},{"id":"three"}]}`)
		case "/redirect/models":
			http.Redirect(w, r, other.URL, http.StatusFound)
		default:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "private upstream error detail")
		}
	}))
	t.Cleanup(upstream.Close)
	box, err := secretbox.New(strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	key, err := box.Seal("synthetic-model-key")
	if err != nil {
		t.Fatal(err)
	}
	repo := NewModelRepository(nil, nil, box, upstream.URL, nil, "")
	connection := providerConnection{Provider: Provider{BaseURL: upstream.URL + "/v1", Protocol: openAIProtocol}, key: key}
	items, err := repo.providerModels(t.Context(), connection)
	if err != nil || len(items) != 3 || items[0].Name != "First" || items[1].Name != "Second" || items[2].Name != "three" {
		t.Fatalf("catalog = %+v, %v", items, err)
	}
	for _, path := range []string{"/redirect", "/error"} {
		connection.BaseURL = upstream.URL + path
		if _, err := repo.providerModels(t.Context(), connection); !errors.Is(err, ErrProviderCatalog) {
			t.Fatalf("unexpected upstream error: %v", err)
		}
	}
	if redirects.Load() != 0 {
		t.Fatal("provider redirect was followed")
	}
}
