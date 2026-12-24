//go:build integration

package filestorage_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestStorageConfigSwitchAndRestoration(t *testing.T) {
	ctx := t.Context()
	db := testdb.Open(t)
	var provider, secret string
	var raw []byte
	if err := db.QueryRowContext(ctx, "SELECT provider,config_json,secret_ciphertext FROM storage_config WHERE id=-1").Scan(&provider, &raw, &secret); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "UPDATE storage_config SET provider=?,config_json=?,secret_ciphertext=? WHERE id=-1", provider, raw, secret)
	})
	box, err := secretbox.New(strings.Repeat("aa", 32))
	if err != nil {
		t.Fatal(err)
	}
	repo := filestorage.New(db, box, testdb.IDGen(t, db, "storage_file"), cache.NewLocal())
	const originalID = "9007199254740993"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/upload" || r.FormValue("appId") != "test" || r.FormValue("policy") == "" {
			t.Error("invalid GFS request")
		}
		_, _ = fmt.Fprintf(w, `{"code":0,"data":{"val":%s}}`, originalID)
	}))
	defer srv.Close()
	cfg := filestorage.Config{Provider: "gfs", URL: srv.URL, AppID: "test", Secret: "fixture"}
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM storage_file WHERE storage_origin=?", cfg.Origin()) })
	load := func(c filestorage.Config) *filestorage.Service {
		t.Helper()
		if err := repo.SaveConfig(ctx, c); err != nil {
			t.Fatal(err)
		}
		svc, err := repo.Storage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	service := load(cfg)
	saved, err := service.Save(ctx, "wxcp-draft-assets/1", "test.png", []byte("\x89PNG\r\n\x1a\n"))
	if err != nil || saved.ID <= 0 || saved.Key != originalID {
		t.Fatalf("save: %+v %v", saved, err)
	}
	reused, err := repo.Register(ctx, cfg.Origin(), originalID, "", "", 0)
	if err != nil || reused.ID != saved.ID {
		t.Fatalf("reused: %+v %v", reused, err)
	}
	oss := load(filestorage.Config{Provider: "oss", Bucket: "demo-test", Region: "cn-shanghai", AccessKeyID: "id", Secret: "secret"})
	if _, err := oss.URL(ctx, saved.ID, "", filestorage.Preview); err == nil {
		t.Fatal("different storage returned previous object")
	}
	cfg.Secret = "rotated"
	restored := load(cfg)
	addr, err := restored.URL(ctx, saved.ID, "", filestorage.Preview)
	if err != nil || !strings.HasPrefix(addr, srv.URL+"/v2/read/") {
		t.Fatalf("restoration: %v", err)
	}
}
