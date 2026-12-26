package openaccount

import (
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestOpenAccountOwnership(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // sqlmock
	repo := NewRepository(db, nil)
	sc := Scope{1, "wxApp", "100"}
	service := NewService(repo, nil, nil, nil)
	rows := func(owner string) *sqlmock.Rows {
		return sqlmock.NewRows([]string{"tenant", "bound", "allowed", "prior", "ownership", "version", "state", "target", "failed", "action", "previous", "name"}).
			AddRow(1, time.UnixMicro(100), 1, 1, owner, 7, "bound", "A", 0, "", "", "")
	}
	m.ExpectQuery("SELECT .*a.auth_status=1").WithArgs("wxApp", "wxApp", "wxApp").WillReturnRows(sqlmock.NewRows([]string{"tenant"}))
	if _, err := service.Resolve(t.Context(), sc.AppID); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	// 迁出迁回或撤权重授，即使租户相同，旧版本也不得再用。
	m.ExpectQuery("SELECT .*a.tenant_bound_at").WillReturnRows(rows("99"))
	if got, err := service.Current(t.Context(), sc); err != nil || got != (Snapshot{State: "pending"}) {
		t.Fatal(got, err)
	}
	// 从未核实成功的记录不构成已纳管关系，重授仍缺权限时可继续网页授权。
	m.ExpectQuery("SELECT .*a.tenant_bound_at").WillReturnRows(sqlmock.NewRows([]string{"tenant", "bound", "allowed", "prior", "ownership", "version", "state", "target", "failed", "action", "previous", "name"}).
		AddRow(1, time.UnixMicro(100), 0, 1, "99", 7, "unmanaged", "", 1, "", "", ""))
	if got, err := service.Current(t.Context(), sc); err != nil || got != (Snapshot{State: "unmanaged"}) {
		t.Fatal(got, err)
	}
	m.ExpectQuery("SELECT a.appid").WillReturnRows(sqlmock.NewRows([]string{"appid", "principal", "bound", "allowed", "tenant", "ownership", "state", "target", "checked", "failed"}).
		AddRow("wxApp", "", time.UnixMicro(100), 0, 1, "99", "unmanaged", "", nil, 1).
		AddRow("wxB", "", time.UnixMicro(100), 0, 1, "99", "bound", "A", time.Now(), 1))
	_, list, err := repo.List(t.Context(), 1, []string{"wxApp", "wxB"}, false)
	if err != nil || len(list) != 2 || list[0] != (Relation{AppID: "wxApp", State: "unmanaged"}) || list[1] != (Relation{AppID: "wxB", State: "pending"}) {
		t.Fatal(list, err)
	}
	m.ExpectBegin()
	m.ExpectQuery("SELECT .*FOR UPDATE").WillReturnRows(rows("100"))
	m.ExpectRollback()
	if _, err := repo.save(t.Context(), sc, binding{Snapshot: Snapshot{"bound", "6", "A"}}, binding{}, groupInfo{}); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenAccountExistingAlias(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // sqlmock
	repo := NewRepository(db, nil)
	m.ExpectBegin()
	m.ExpectQuery("SELECT id FROM open_account WHERE tenant_id=.* AND open_appid=").WithArgs(2, "A").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(11))
	m.ExpectExec("UPDATE open_account SET checked_at=NOW.* WHERE tenant_id=").WithArgs(2, "A").WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectCommit()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.touchGroup(t.Context(), tx, 2, "A", groupInfo{"other", "created"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
