//go:build integration

package officialcontent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestDraftAssetRoundTripAndScope(t *testing.T) {
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	const gfsID = int64(9007199254740993)
	var reads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/upload":
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%d}}`, gfsID)
		case strings.HasPrefix(r.URL.Path, "/read/url/"):
			reads++
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, "http://"+r.Host+"/object")
		case r.URL.Path == "/object":
			_, _ = w.Write(imageBytes.Bytes())
		default:
			t.Errorf("unexpected GFS call %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	newGFS := func(appID string) *gfs.Client {
		t.Helper()
		client, err := gfs.New(gfs.Config{URL: srv.URL, AppID: appID, AppSecret: "app", PublicReadSecret: "read"})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	client := newGFS("wxcp")
	db := testdb.Open(t)
	scope := Scope{TenantID: 975511, AppID: "wxasset",
		Recheck: func(context.Context) error { return nil }}
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM official_draft_asset WHERE tenant_id=? AND appid=?", scope.TenantID, scope.AppID)
	})
	svc := New(Deps{
		Jobs: NewRepository(db, testdb.IDGen(t, db, "official_draft_asset")),
		GFS:  func(context.Context) (*gfs.Client, error) { return client, nil },
	})
	asset, err := svc.UploadDraftAsset(t.Context(), scope, "draft.png", imageBytes.Bytes())
	if err != nil || asset.ID <= 0 || asset.GFSFileID != gfsID {
		t.Fatalf("upload=%+v err=%v", asset, err)
	}
	wrongTenant, wrongApp := scope, scope
	wrongTenant.TenantID++
	wrongApp.AppID = "wxother"
	for _, denied := range []Scope{wrongTenant, wrongApp} {
		if _, _, err := svc.ReadDraftAsset(t.Context(), denied, asset.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("wrong scope got %v", err)
		}
	}
	if reads != 0 {
		t.Fatalf("denied caller initiated %d reads", reads)
	}
	data, typ, err := svc.ReadDraftAsset(t.Context(), scope, asset.ID)
	if err != nil || typ != "image/png" || !bytes.Equal(data, imageBytes.Bytes()) {
		t.Fatalf("read type=%q len=%d err=%v", typ, len(data), err)
	}
	client = newGFS("other-app")
	if _, _, err := svc.ReadDraftAsset(t.Context(), scope, asset.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("changed asset origin got %v", err)
	}
}
