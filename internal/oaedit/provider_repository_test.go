package oaedit

import (
	"encoding/json"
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

func TestProviderResponseNeverSerializesWebhookSecrets(t *testing.T) {
	item := Provider{ID: 41, Name: "ToAPIs", BaseURL: "https://api.example.com/v1", Protocol: openAIProtocol,
		Platform: "toapis", WebhookSecretConfigured: true}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	body := string(data)
	for _, forbidden := range []string{"current-secret", "previous-secret", "ciphertext"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("provider response contains %q: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, `"platform":"toapis"`) || !strings.Contains(body, `"webhook_secret_configured":true`) {
		t.Fatalf("provider response omitted platform state: %s", body)
	}
}

func TestMigratedProviderAPIBase(t *testing.T) {
	for _, base := range []string{"", "/v1"} {
		t.Run("base="+base, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer saved-key" {
					t.Error("request did not reuse the stored provider key")
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == base+"/models":
					_, _ = io.WriteString(w, `{"data":[{"id":"deepseek-flash","name":"DeepSeek Flash"}]}`)
				case r.Method == http.MethodPost && r.URL.Path == base+"/chat/completions":
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(upstream.Close)
			box, err := secretbox.New(strings.Repeat("01", 32))
			if err != nil {
				t.Fatal(err)
			}
			key, err := box.Seal("saved-key")
			if err != nil {
				t.Fatal(err)
			}
			endpoint := upstream.URL + base + "/"
			repo := NewModelRepository(nil, nil, box, endpoint, nil, "")
			p := providerConnection{Provider: Provider{BaseURL: endpoint, Protocol: openAIProtocol}, key: key, legacyEndpoint: endpoint}
			models, err := repo.providerModels(t.Context(), p)
			if err != nil || len(models) != 1 || models[0] != (UpstreamModel{ID: "deepseek-flash", Name: "DeepSeek Flash"}) {
				t.Fatalf("migrated provider catalog = %+v, %v", models, err)
			}
			client, err := repo.providerModel(p, models[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.Stream(t.Context(), "system", "user", func(ModelDelta) error { return nil }); err != nil {
				t.Fatal(err)
			}
			p.legacyEndpoint = upstream.URL + "/custom-inference"
			legacy, err := repo.providerModel(p, models[0].ID)
			if err != nil || legacy.endpoint != p.legacyEndpoint {
				t.Fatalf("custom chat endpoint was not preserved: %v", err)
			}
		})
	}
}
