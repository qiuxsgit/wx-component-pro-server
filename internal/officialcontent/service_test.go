package officialcontent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type renewingToken struct{ refreshed bool }

func (r *renewingToken) Token(context.Context, string) (string, error) {
	if r.refreshed {
		return "fresh-token", nil
	}
	return "expired-token", nil
}

func (r *renewingToken) Invalidate(context.Context, string) error {
	r.refreshed = true
	return nil
}

func TestMaterialUploadRetriesExplicitTokenFailureAndResendsFile(t *testing.T) {
	var calls int
	file := []byte{0xff, 0xd8, 0xff, 0xaa, 0xbb, 0xcc}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		reader, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		part, err := reader.NextPart()
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		data, err := io.ReadAll(part)
		if err != nil || part.FormName() != "media" || !bytes.Equal(data, file) {
			t.Errorf("upload %d: %x, err=%v", calls, data, err)
		}
		if r.URL.Query().Get("access_token") == "expired-token" {
			_, _ = io.WriteString(w, `{"errcode":42001,"errmsg":"expired"}`)
			return
		}
		_, _ = io.WriteString(w, `{"media_id":"crop.jpg"}`)
	}))
	defer upstream.Close()
	svc := New(Deps{Wx: wxopen.NewClient(wxopen.WithBaseURL(upstream.URL)), Tokens: &renewingToken{}, Profiles: publishTestAccount{}})
	var ownershipChecks int
	scope := Scope{TenantID: 1, AppID: "wxtest", Recheck: func(context.Context) error { ownershipChecks++; return nil }}
	got, err := svc.UploadMaterial(t.Context(), scope, MaterialUpload{Kind: "image", Name: "cover.jpg", Size: int64(len(file)), File: bytes.NewReader(file)}, false)
	if err != nil || got.MediaID != "crop.jpg" || calls != 2 || ownershipChecks != 2 {
		t.Fatalf("upload=%+v err=%v calls=%d checks=%d", got, err, calls, ownershipChecks)
	}
}

func TestMaterialDeletionRejectsDisguisedHistoricalArticles(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/material/get_material" {
			t.Errorf("unexpected WeChat write: %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"news_item":[{"title":"旧图文"}]}`)
	}))
	defer upstream.Close()
	svc := New(Deps{Wx: wxopen.NewClient(wxopen.WithBaseURL(upstream.URL)), Tokens: publishTestAccount{}, Profiles: publishTestAccount{}})
	scope := Scope{TenantID: 1, AppID: "wxtest", Recheck: func(context.Context) error { t.Error("reached write check"); return nil }}
	var input InputError
	if err := svc.DeleteMaterial(t.Context(), scope, "image", "historical"); !errors.As(err, &input) {
		t.Fatalf("expected read-only error, got %v", err)
	}
}
