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
	"strconv"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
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

func TestPushStoresCoverSeparatelyAndReusesLegacyMedia(t *testing.T) {
	s, scope := platformDraftFixture(t)
	db := s.Jobs.db
	s.Jobs.ids = testdb.IDGen(t, db, "official_platform_draft", "official_draft_asset", "official_draft_media")
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM official_draft_media WHERE appid=?", scope.AppID)
		testdb.Exec(t, db, "DELETE FROM official_draft_asset WHERE tenant_id=? AND appid=?", scope.TenantID, scope.AppID)
	})

	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	var coverUploads, bodyUploads int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/read/url/"):
			_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%q}}`, "http://"+r.Host+"/object")
		case r.URL.Path == "/object":
			_, _ = w.Write(data.Bytes())
		case r.URL.Path == "/cgi-bin/material/add_material":
			coverUploads++
			_, _ = fmt.Fprintf(w, `{"media_id":"cover-%d"}`, coverUploads)
		case r.URL.Path == "/cgi-bin/media/uploadimg":
			bodyUploads++
			_, _ = w.Write([]byte(`{"url":"https://mmbiz.qpic.cn/body"}`))
		case r.URL.Path == "/cgi-bin/draft/add":
			// Confirmed image uploads must survive a rejected draft submission.
			_, _ = w.Write([]byte(`{"errcode":45009,"errmsg":"quota"}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client, err := gfs.New(gfs.Config{URL: server.URL, AppID: "wxcp", AppSecret: "app", PublicReadSecret: "read"})
	if err != nil {
		t.Fatal(err)
	}
	s.GFS = func(context.Context) (*gfs.Client, error) { return client, nil }
	s.Wx, s.Cache = wxopen.NewClient(wxopen.WithBaseURL(server.URL)), cache.NewLocal()
	s.Profiles, s.Tokens = publishTestAccount{}, publishTestAccount{}
	scope.Recheck = func(context.Context) error { return nil }
	ctx := t.Context()
	assetID := func(fileID int64) string {
		t.Helper()
		asset := DraftAsset{GFSFileID: fileID, GFSOrigin: client.Origin(), ContentType: "image/png", Size: int64(data.Len())}
		if err := s.Jobs.insertDraftAsset(ctx, scope, &asset); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(asset.ID, 10)
	}
	coverA, coverB, bodyAsset := assetID(9501), assetID(9502), assetID(9503)
	draft, err := s.CreatePlatformDraft(ctx, scope, []PlatformArticle{{
		Title: "图片上传", Content: `<p>正文</p><img data-draft-asset="` + bodyAsset + `">`, CoverAssetID: coverA,
	}})
	if err != nil {
		t.Fatal(err)
	}
	articleID := draft.Articles[0].ID
	var nextID int64
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(id),0)+1 FROM official_draft_media").Scan(&nextID); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "INSERT INTO official_draft_media(id,appid,gfs_origin,gfs_file_id,article_id,media_value) VALUES(?,?,?,?,?,?)",
		nextID, scope.AppID, client.Origin(), 9501, articleID, "cover-from-existing-version")
	// Start the same local counter after the fixture's seeded legacy row.
	s.Jobs.ids = testdb.IDGen(t, db, "official_platform_draft", "official_draft_asset", "official_draft_media", "official_draft_push")

	push := func() {
		t.Helper()
		result, err := s.PushPlatformDraft(ctx, scope, draft.ID, draft.Revision, false)
		if err != nil || result.WechatState != "failed" || result.Revision != draft.Revision {
			t.Fatalf("push = %+v, %v", result, err)
		}
	}
	push()
	if coverUploads != 0 || bodyUploads != 1 {
		t.Fatalf("legacy reuse: cover=%d body=%d", coverUploads, bodyUploads)
	}
	draft.Articles[0].CoverAssetID = coverB
	draft, err = s.UpdatePlatformDraft(ctx, scope, draft.ID, draft.Revision, draft.Articles)
	if err != nil {
		t.Fatal(err)
	}
	push()
	push()
	if coverUploads != 1 || bodyUploads != 1 {
		t.Fatalf("retry: cover=%d body=%d", coverUploads, bodyUploads)
	}
	var legacyRows int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM official_draft_media WHERE appid=? AND article_id=?", scope.AppID, articleID).Scan(&legacyRows); err != nil {
		t.Fatal(err)
	}
	if legacyRows != 1 {
		t.Fatalf("正文映射表出现了新的封面记录，封面行数 = %d", legacyRows)
	}
}
