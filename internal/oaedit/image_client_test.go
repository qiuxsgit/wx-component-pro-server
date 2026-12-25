package oaedit

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestImageGenerationMeteringFixtures(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, adapter, model, reply string
		meter                       PriceMeter
		verify                      func(*testing.T, map[string]any)
	}{
		{"Seedream count", "seedream", "custom-deployment-id", `{"generated_images":1,"output_tokens":7}`, ImageCount, func(t *testing.T, body map[string]any) {
			t.Helper()
			_, hasGroupMode := body["sequential_image_generation"]
			if hasGroupMode || body["response_format"] != "b64_json" || body["watermark"] != false || body["size"] != "2x3" {
				t.Fatalf("wrong Seedream single image payload: %#v", body)
			}
		}},
		{"GPT token", "openai", "doubao-seedream-other", `{"input_tokens":10,"input_tokens_details":{"text_tokens":10,"image_tokens":0},"output_tokens":18}`, ImageToken, func(t *testing.T, body map[string]any) {
			t.Helper()
			if body["n"] != float64(1) || body["quality"] != "medium" || body["output_format"] != "png" {
				t.Fatalf("wrong GPT single image payload: %#v", body)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/images/generations" || r.Header.Get("Authorization") != "Bearer key" {
					t.Errorf("unexpected image request %s %s", r.Method, r.URL.Path)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
					return
				}
				if body["model"] != tc.model || body["prompt"] != "A shopfront" {
					t.Errorf("unexpected request fields %#v", body)
				}
				tc.verify(t, body)
				header := "X-Request-Id"
				if tc.meter == ImageCount {
					header = "X-Tt-Logid"
				}
				w.Header().Set(header, "request-7")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data":  []map[string]string{{"b64_json": base64.StdEncoding.EncodeToString(pngBytes.Bytes())}},
					"usage": json.RawMessage(tc.reply),
				})
			}))
			t.Cleanup(srv.Close)
			result, err := Generate(t.Context(), SelectedImageModel{Adapter: tc.adapter, Model: tc.model, Key: "key", Endpoint: srv.URL + "/images/generations", HTTPClient: srv.Client(), Spec: ImageSpec{Width: 2, Height: 3, Quality: "medium"}, Meter: tc.meter}, "A shopfront")
			if err != nil || result.RequestID != "request-7" || !bytes.Equal(result.Bytes, pngBytes.Bytes()) || result.Usage == nil {
				t.Fatalf("bad generation result %+v err=%v", result, err)
			}
			if got := result.Usage.OutputSizes[0].Pixels(); got != 6 {
				t.Fatalf("expected six measured output pixels, got %d", got)
			}
			if tc.meter == ImageCount && result.Usage.OutputImages != 1 {
				t.Fatalf("image count not preserved: %+v", result.Usage)
			}
			if tc.meter == ImageToken && (result.Usage.TextInput != 10 || result.Usage.ImageOutput != 18) {
				t.Fatalf("image token details not preserved: %+v", result.Usage)
			}
		})
	}
}

func TestImageGenerationDoesNotFollowRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			t.Error("image client followed redirect")
		}
		w.Header().Set("Location", "/redirect")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)
	if _, err := Generate(t.Context(), SelectedImageModel{Adapter: "openai", Model: "gpt-image-1.5", Key: "key", Endpoint: srv.URL, HTTPClient: srv.Client(), Spec: ImageSpec{Width: 2, Height: 3, Quality: "medium"}, Meter: ImageToken}, "test"); err == nil {
		t.Fatal("redirect should fail")
	}
}

func TestImageAdapterResultURLAndMissingUsage(t *testing.T) {
	pngData := validPNG(t)
	for _, adapter := range []string{"openai", "seedream", "toapis"} {
		t.Run(adapter, func(t *testing.T) {
			const data = `{"data":[{"url":"https://images.example.com/file"}]}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if adapter == "toapis" {
					if r.Method == "POST" {
						_, _ = io.WriteString(w, `{"id":"task","status":"pending"}`)
						return
					}
					_, _ = io.WriteString(w, `{"id":"task","status":"completed","billing":{"status":"settled","cost_usd":"0.1"},"result":`+data+`}`)
					return
				}
				_, _ = io.WriteString(w, data)
			}))
			defer srv.Close()
			m := SelectedImageModel{Adapter: adapter, BaseURL: srv.URL, Endpoint: srv.URL, Key: "private", HTTPClient: srv.Client(), Model: "model", Spec: ImageSpec{Width: 2, Height: 3}, Meter: ImageCount}
			m.downloadClient = &http.Client{Transport: toAPIsRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != "https://images.example.com/file" || r.Header.Get("Authorization") != "" {
					t.Fatal("invalid result request")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(pngData))}, nil
			})}
			out, err := Generate(t.Context(), m, "test")
			if adapter == "toapis" {
				if err != nil || out.TaskID != "task" || len(out.Bytes) > 0 {
					t.Fatalf("submit %+v %v", out, err)
				}
				out, err = Query(t.Context(), m, out.TaskID)
				if out.CostUSD != "0.1" {
					t.Error("lost cost")
				}
			}
			if err != nil || out.Review || !bytes.Equal(out.Bytes, pngData) || out.Usage == nil || out.Usage.OutputImages != 1 {
				t.Fatalf("count %+v %v", out, err)
			}
			m.Meter = ImageToken
			out, err = Generate(t.Context(), m, "test")
			if adapter == "toapis" {
				if err == nil {
					t.Fatal("toapis cannot use token pricing")
				}
			} else if err != nil || !out.Review || out.Usage != nil || !bytes.Equal(out.Bytes, pngData) {
				t.Fatalf("token %+v %v", out, err)
			}
		})
	}
}

func TestImageAdapterFailures(t *testing.T) {
	for _, tc := range []struct {
		adapter string
		query   bool
		status  int
		body    string
		want    error
		refund  bool
	}{
		{"openai", false, 400, `{"error":{"code":"invalid"}}`, ErrImageRejected, false},
		{"openai", false, 400, `{"id":"task","error":{"code":"invalid"},"billing":{"status":"settled"}}`, ErrImageGeneration, false},
		{"openai", false, 502, `{"error":{"code":"invalid"}}`, ErrImageGeneration, false},
		{"openai", false, 200, `{"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString(malformedPNG()) + `"}]}`, ErrImageGeneration, false},
		{"toapis", false, 400, `{"error":{"code":"invalid"}}`, ErrImageRejected, false},
		{"toapis", true, 400, `{"error":{"code":"invalid"}}`, ErrImagePending, false},
		{"toapis", true, 503, "", ErrImagePending, false},
		{"toapis", true, 200, `{"id":"task","status":"failed","billing":{"status":"refunded"}}`, ErrImageRejected, true},
		{"toapis", true, 200, `{"id":"task","status":"failed"}`, ErrImageGeneration, false},
	} {
		client := &http.Client{Transport: toAPIsRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		m := SelectedImageModel{Adapter: tc.adapter, Model: "model", Key: "k", HTTPClient: client, BaseURL: "https://provider.example", Endpoint: "https://provider.example", Meter: ImageCount, Spec: ImageSpec{Width: 2, Height: 3}}
		var out ImageResult
		var err error
		if tc.query {
			out, err = Query(t.Context(), m, "task")
		} else {
			out, err = Generate(t.Context(), m, "test")
		}
		if !errors.Is(err, tc.want) || out.Refunded != tc.refund {
			t.Errorf("case %+v got %+v %v", tc, out, err)
		}
	}
}

func TestImageTimeoutAndSnapshot(t *testing.T) {
	m := SelectedImageModel{ID: 13, ProviderID: 19, Adapter: "toapis", Model: "custom", Meter: ImageCount, Spec: ImageSpec{Width: 2, Height: 3}, BaseURL: "https://api.example", Endpoint: "https://api.example/private", Key: "secret"}
	calls := 0
	m.HTTPClient = &http.Client{Transport: toAPIsRoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, context.DeadlineExceeded
	})}
	out, err := Generate(t.Context(), m, "test")
	if err == nil || !out.Review || errors.Is(err, ErrImagePending) || errors.Is(err, ErrImageRejected) || calls != 1 {
		t.Fatalf("timeout %+v %v", out, err)
	}
	if _, err := Query(t.Context(), m, "task"); !errors.Is(err, ErrImagePending) || calls != 2 {
		t.Fatalf("query: %v", err)
	}
	raw, err := json.Marshal(m)
	if err != nil || bytes.Contains(raw, []byte("secret")) || bytes.Contains(raw, []byte("private")) || bytes.Contains(raw, []byte("HTTPClient")) {
		t.Fatal("serialized runtime connection")
	}
	var snap SelectedImageModel
	if err := json.Unmarshal(raw, &snap); err != nil || snap.Adapter != m.Adapter || snap.ProviderID != m.ProviderID || snap.BaseURL != m.BaseURL || snap.Spec != m.Spec {
		t.Fatal("missing snapshot information")
	}
}

func TestImageBillingConflicts(t *testing.T) {
	for _, tc := range []struct {
		usage    string
		conflict bool
	}{
		{`{"charge_type":"per_request","requests":1}`, false},
		{`{"charge_type":"per_image","results":2}`, true},
		{`{"charge_type":"per_request","requests":0}`, true},
		{`null`, false},
	} {
		if reported, conflict := imageBillingEvidence(json.RawMessage(tc.usage)); conflict != tc.conflict || (tc.usage == "null" && reported) {
			t.Errorf("unexpected conflict check: %s", tc.usage)
		}
	}
}

func TestImageAdapterCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name          string
		async, tokens bool
	}{
		{"openai", false, true}, {"seedream", false, true}, {"toapis", true, false},
	} {
		a, ok := imageAdapters[tc.name]
		if !ok || a.generate == nil || (a.query != nil) != tc.async || a.tokens != tc.tokens {
			t.Errorf("wrong capabilities for %s", tc.name)
		}
	}
	if _, err := Query(t.Context(), SelectedImageModel{Adapter: "openai"}, "task"); !errors.Is(err, ErrImageGeneration) {
		t.Fatal("sync adapter accepted a task ID")
	}
}
