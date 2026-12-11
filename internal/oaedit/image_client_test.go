package oaedit

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestImageGenerationMeteringFixtures(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, model, reply string
		meter              PriceMeter
		verify             func(*testing.T, map[string]any)
	}{
		{"Seedream count", "doubao-seedream-4-0-250828", `{"generated_images":1,"output_tokens":7}`, ImageCount, func(t *testing.T, body map[string]any) {
			t.Helper()
			if body["response_format"] != "b64_json" || body["sequential_image_generation"] != "disabled" || body["size"] != "2x3" {
				t.Fatalf("wrong Seedream single image payload: %#v", body)
			}
		}},
		{"GPT token", "gpt-image-1.5", `{"input_tokens":10,"input_tokens_details":{"text_tokens":10,"image_tokens":0},"output_tokens":18}`, ImageToken, func(t *testing.T, body map[string]any) {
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
			result, err := generateImage(t.Context(), srv.URL+"/images/generations", "key", tc.model, srv.Client(),
				ImageSpec{Width: 2, Height: 3, Quality: "medium"}, tc.meter, "A shopfront")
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
	if _, err := generateImage(t.Context(), srv.URL, "key", "gpt-image-1.5", srv.Client(),
		ImageSpec{Width: 2, Height: 3, Quality: "medium"}, ImageToken, "test"); err == nil {
		t.Fatal("redirect should fail")
	}
}
