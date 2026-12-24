//go:build integration

package testdb

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
)

// FileStorage temporarily points the locked integration database at a test GFS.
func FileStorage(t *testing.T, db *sql.DB, endpoint string) func(context.Context) (*filestorage.Service, error) {
	t.Helper()
	var provider, secret string
	var raw []byte
	if err := db.QueryRow("SELECT provider,config_json,secret_ciphertext FROM storage_config WHERE id=-1").Scan(&provider, &raw, &secret); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	r := filestorage.New(db, box, IDGen(t, db, "storage_file"), cache.NewLocal())
	cfg := filestorage.Config{Provider: "gfs", URL: endpoint, AppID: "demo", Secret: "demo-secret"}
	if err = r.SaveConfig(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		Exec(t, db, "UPDATE storage_config SET provider=?,config_json=?,secret_ciphertext=? WHERE id=-1", provider, raw, secret)
		Exec(t, db, "DELETE FROM storage_file WHERE storage_origin=?", cfg.Origin())
	})
	return r.Storage
}
