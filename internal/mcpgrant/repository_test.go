package mcpgrant

import (
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestFeatureDiffPreservesUnchangedRows(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	m.ExpectBegin()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant WHERE token_kind=").WithArgs(Platform, int64(7)).WillReturnRows(sqlmock.NewRows([]string{"id", "permission"}).AddRow(7, "keep").AddRow(7, "remove"))
	m.ExpectExec("DELETE FROM mcp_function_grant WHERE token_kind=").WithArgs(Platform, int64(7), "remove").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO mcp_function_grant").WithArgs(int64(1), Platform, int64(7), "new").WillReturnResult(sqlmock.NewResult(1, 1))
	m.ExpectCommit()
	err = SaveFeatures(t.Context(), tx, idgen.New(cache.NewLocal(), 1, 1), Platform, 7, []string{"keep", "new", "new"})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPermissionListSeparatesIssuers(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, kind := range []string{Personal, Platform} {
		m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs(kind, int64(7), int64(8)).WillReturnRows(sqlmock.NewRows([]string{"id", "key"}).AddRow(7, kind))
		got, err := Features(t.Context(), db, kind, []int64{7, 8})
		if err != nil || len(got[7]) != 1 || got[7][0] != kind || len(got[8]) != 0 {
			t.Fatal(got, err)
		}
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestProjectAndAccountAreIndependent(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	m.ExpectBegin()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	m.ExpectQuery("SELECT token_id,resource_type,resource_key FROM mcp_project_grant").WithArgs(int64(7)).WillReturnRows(sqlmock.NewRows([]string{"id", "type", "key"}).AddRow(7, "authorizer", "12").AddRow(7, "project", "12"))
	m.ExpectExec("DELETE FROM mcp_project_grant").WithArgs(int64(7), "project", "12").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO mcp_project_grant").WithArgs(int64(1), int64(7), "project", "*").WillReturnResult(sqlmock.NewResult(1, 1))
	m.ExpectCommit()
	err = SaveResources(t.Context(), tx, idgen.New(cache.NewLocal(), 1, 1), 7, []Resource{{Type: "authorizer", Key: "12"}, {Type: "project", Key: "*"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
