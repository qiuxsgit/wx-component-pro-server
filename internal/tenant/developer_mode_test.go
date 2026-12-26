package tenant_test

import (
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestDeveloperModeToggle(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	repo := tenant.NewRepository(db, nil)
	row := func(enabled bool) *sqlmock.Rows {
		return sqlmock.NewRows(strings.Fields("id name owner creator status created updated identifier remark developer_mode")).
			AddRow(9, "workspace", 1, nil, tenant.StatusActive, time.Now(), time.Now(), "workspace", "", enabled)
	}
	for _, enabled := range []bool{true, false} {
		m.ExpectBegin()
		m.ExpectQuery("SELECT .*t.developer_mode FROM tenant t .* FOR UPDATE").WithArgs(9, tenant.StatusDeleted).WillReturnRows(row(!enabled))
		m.ExpectExec("UPDATE tenant SET developer_mode = [?], updated_at = [?] WHERE id = [?]").WithArgs(enabled, sqlmock.AnyArg(), 9).WillReturnResult(sqlmock.NewResult(0, 1))
		m.ExpectCommit()
		if err := repo.SetDeveloperMode(t.Context(), 9, enabled); err != nil {
			t.Fatal(err)
		}
		m.ExpectQuery("SELECT .*t.developer_mode FROM tenant t").WithArgs(9, tenant.StatusDeleted).WillReturnRows(row(enabled))
		got, err := repo.Get(t.Context(), 9)
		if err != nil || got.DeveloperMode != enabled {
			t.Fatalf("tenant=%+v err=%v", got, err)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
