package wxopen

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScreenshotMaterialPermanentFailure(t *testing.T) {
	for _, tc := range []struct {
		name      string
		code      int
		body      string
		permanent bool
	}{
		{"forbidden", 403, "", true},
		{"remote error", 502, "", false},
		{"rate limit", 429, "", false},
		{"oversize", 200, strings.Repeat("x", (10<<20)+1), true},
		{"bad JSON", 200, `{"errcode":`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer s.Close()
			c := NewClient(WithBaseURL(s.URL))
			_, err := c.GetOfficialMaterial(t.Context(), "token", "a")
			if err == nil || errors.Is(err, ErrInvalidMaterial) != tc.permanent {
				t.Fatalf("unexpected error classification: %v", err)
			}
		})
	}
}

func TestOfficialContentDraftListUsesAuthorizerToken(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/draft/batchget" || r.URL.Query().Get("access_token") != "authorizer-token" {
			t.Errorf("unexpected draft request: %s", r.URL)
		}
		var query struct {
			Offset int `json:"offset"`
			Count  int `json:"count"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil || query.Offset != 3 || query.Count != 4 {
			t.Errorf("pagination: %+v, %v", query, err)
		}
		_, _ = io.WriteString(w, `{"total_count":6,"item":[{"media_id":"media-1","update_time":1796540800,"content":{"news_item":[{"title":"第一篇","unknown":"keep"},{"title":"第二篇"}]}}]}`)
	}))
	defer s.Close()
	c := NewClient(WithBaseURL(s.URL))
	page, err := c.ListOfficialDrafts(context.Background(), "authorizer-token", 3, 4)
	if err != nil || page.Total != 6 || len(page.Items) != 1 || page.Items[0].MediaID != "media-1" || len(page.Items[0].Content.Articles) != 2 {
		t.Fatalf("drafts: %+v, %v", page, err)
	}
	if got := string(page.Items[0].Content.Articles[0]["unknown"]); got != `"keep"` {
		t.Fatalf("dropped upstream field: %s", got)
	}
}

func TestOfficialContentRecognizesMediaErrors(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"errcode":40007,"errmsg":"invalid media_id"}`)
	}))
	defer s.Close()
	c := NewClient(WithBaseURL(s.URL))
	_, err := c.GetOfficialMaterial(context.Background(), "token", "missing")
	var wxErr *APIError
	if !errors.As(err, &wxErr) || wxErr.ErrCode != 40007 {
		t.Fatalf("expected WeChat material error, got %v", err)
	}
}

func TestOfficialContentVideoUploadAndPublishIDs(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/material/add_material":
			f, file, err := r.FormFile("media")
			if err != nil {
				t.Error(err)
				return
			}
			defer f.Close() //nolint:errcheck
			data, _ := io.ReadAll(f)
			if file.Filename != "clip.mp4" || string(data) != "video" || r.URL.Query().Get("type") != "video" || !strings.Contains(r.FormValue("description"), `"introduction":"门店"`) {
				t.Errorf("unexpected upload: %+v", file)
			}
			_, _ = io.WriteString(w, `{"media_id":"m-video"}`)
		case "/cgi-bin/freepublish/submit":
			_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok","publish_id":9007199254740993,"msg_data_id":"9007199254740994"}`)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer s.Close()
	c := NewClient(WithBaseURL(s.URL))
	m, err := c.UploadOfficialMaterial(context.Background(), "token", "video", "clip.mp4", "标题", "门店", strings.NewReader("video"))
	if err != nil || m.MediaID != "m-video" {
		t.Fatalf("upload: %+v, %v", m, err)
	}
	job, err := c.SubmitOfficialPublish(context.Background(), "token", "draft")
	if err != nil || string(job.PublishID) != "9007199254740993" || string(job.MessageDataID) != "9007199254740994" {
		t.Fatalf("publish id: %+v, %v", job, err)
	}
}
