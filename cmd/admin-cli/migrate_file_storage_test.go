package main

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestMigrateStorageJSON(t *testing.T) {
	origin := strings.Repeat("a", 64)
	resolve := func(o, k string) (string, error) {
		if o != origin || k != "9007199254740993" {
			t.Fatal(o, k)
		}
		return "400", nil
	}
	for _, tc := range []struct{ kind, raw, want string }{
		{"screenshots", `[{"origin":"$","file_id":"9007199254740993"},{"origin":"$","file_id":"9007199254740993"}]`, `["400","400"]`},
		{"covers", `{"01":{"gfs_origin":"$","gfs_file_id":9007199254740993,"media_id":"wx"}}`, `{"01":{"file_id":"400","media_id":"wx"}}`},
		{"result", `{"File":{"origin":"$","id":"9007199254740993","size":9},"Usage":9007199254740993}`, `{"File":{"id":"400","size":9},"Usage":9007199254740993}`},
	} {
		got, err := convertStorageJSON(tc.kind, []byte(strings.ReplaceAll(tc.raw, "$", origin)), resolve)
		if err != nil || !json.Valid(got) || string(got) != tc.want {
			t.Fatalf("%s %s %v", tc.kind, got, err)
		}
	}
}

func TestDraftStorageIDs(t *testing.T) {
	ids, err := draftStorageIDs([]byte(`[{"cover_asset_id":"9007199254740993","content":"<p>text data-draft-asset</p><img data-draft-asset='42'>"}]`))
	if err != nil || len(ids) != 2 || ids[0] != 9007199254740993 || ids[1] != 42 {
		t.Fatal(ids, err)
	}
	if _, err = draftStorageIDs([]byte(`[{"cover_asset_id":"invalid"}]`)); err == nil {
		t.Fatal("accepted invalid id")
	}
}

func TestStorageConflictAndResume(t *testing.T) {
	m := fileMigration{origin: "old", objects: map[string]string{"42": "99"}}
	for _, tc := range []struct {
		src, key, target string
		fail             bool
	}{
		{"old", "42", "99", false}, {"old", "42", "98", true}, {"other", "42", "", true}, {"", "42", "", true}, {"old", "-1", "", true}, {"old", "42", "", false},
	} {
		if err := m.row(t.Context(), fileColumn{}, 1, []byte(tc.key), tc.src, []byte(tc.target)); (err != nil) != tc.fail {
			t.Fatal(tc, err)
		}
	}
	if m.pending != 1 {
		t.Fatal(m.pending)
	}
}

func TestVerifyOALinks(t *testing.T) {
	for _, tc := range []struct {
		draftAsset bool
		imageKey   string
		valid      bool
	}{
		{true, "901", true}, {false, "901", false}, {true, "902", false},
	} {
		db, server, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		oa, client, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		m := fileMigration{db: db, oa: oa, out: io.Discard}
		client.ExpectQuery("SELECT id FROM official_draft_media").WillReturnRows(sqlmock.NewRows([]string{"id"}))
		client.ExpectQuery("SELECT id,tenant_id,appid,articles").WillReturnRows(sqlmock.NewRows([]string{"id", "tenant", "app", "articles"}).AddRow(5, 10, "wx", `[{"cover_asset_id":"321"}]`))
		assets := sqlmock.NewRows([]string{"found"})
		if tc.draftAsset {
			assets.AddRow(1)
		}
		client.ExpectQuery("SELECT 1 FROM official_draft_asset").WithArgs(10, "wx", 321).WillReturnRows(assets)
		if tc.draftAsset {
			client.ExpectQuery("FROM official_image_link").WillReturnRows(sqlmock.NewRows([]string{"id", "job", "tenant", "app", "actor", "old", "origin", "file"}).AddRow(5, 10, 12, "wx", 15, 901, "source", 2))
			server.ExpectQuery("FROM image_job").WithArgs(10, 12, "wx", 15).WillReturnRows(sqlmock.NewRows([]string{"id", "origin", "file"}).AddRow(tc.imageKey, "source", "2"))
		}
		if err := m.verifyOA(t.Context()); (err == nil) != tc.valid {
			t.Fatal(tc, err)
		}
		if err := errors.Join(server.ExpectationsWereMet(), client.ExpectationsWereMet()); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		_ = oa.Close()
	}
}
