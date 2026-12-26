package openaccount

import (
	"errors"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestUnionIDMapping(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // sqlmock
	s := NewService(NewRepository(db, idgen.New(cache.NewLocal(), 1, 1)), nil, nil, nil)
	sc := Scope{1, "wxA", "100"}
	snap := Snapshot{"bound", "7", "A"}
	lock := func(version int) {
		m.ExpectBegin()
		m.ExpectQuery("SELECT .*a.account_type=2 FOR UPDATE").WillReturnRows(sqlmock.NewRows([]string{"tenant", "bound", "allowed", "prior", "ownership", "version", "state", "target", "failed", "action", "previous", "name"}).AddRow(1, time.UnixMicro(100), 1, 1, "100", version, "bound", "A", 0, "", "", ""))
	}
	if err := s.SaveMP(t.Context(), sc, snap, "oA", "  \t"); err != nil {
		t.Fatal(err)
	}
	lock(7)
	m.ExpectQuery("SELECT unionid,conflict FROM mp_union_identity").WithArgs("7", "oA").WillReturnRows(sqlmock.NewRows([]string{"unionid", "conflict"}))
	m.ExpectExec("INSERT INTO mp_union_identity").WithArgs(1, 1, "wxA", "100", "7", "A", "oA", "u1").WillReturnResult(sqlmock.NewResult(1, 1))
	m.ExpectCommit()
	if err := s.SaveMP(t.Context(), sc, snap, "oA", "u1"); err != nil {
		t.Fatal(err)
	}
	lock(7)
	m.ExpectQuery("SELECT unionid,conflict FROM mp_union_identity").WithArgs("7", "oA").WillReturnRows(sqlmock.NewRows([]string{"unionid", "conflict"}).AddRow("u1", 0))
	m.ExpectRollback()
	if got, err := s.LookupMP(t.Context(), sc, snap, "oA"); got != "u1" || err != nil {
		t.Fatal(got, err)
	}
	if err := s.SaveMP(t.Context(), sc, snap, "oA", ""); err != nil {
		t.Fatal(err)
	}
	lock(8)
	m.ExpectRollback()
	if err := s.SaveMP(t.Context(), sc, snap, "oA", "u1"); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	lock(7)
	m.ExpectQuery("SELECT unionid,conflict FROM mp_union_identity").WithArgs("7", "oA").WillReturnRows(sqlmock.NewRows([]string{"unionid", "conflict"}).AddRow("u1", 0))
	m.ExpectExec("UPDATE mp_union_identity SET conflict=1 WHERE binding_id=").WithArgs("7", "oA").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectCommit()
	if err := s.SaveMP(t.Context(), sc, snap, "oA", "u2"); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	lock(7)
	m.ExpectQuery("SELECT unionid,conflict FROM mp_union_identity").WithArgs("7", "oA").WillReturnRows(sqlmock.NewRows([]string{"unionid", "conflict"}).AddRow("u1", 1))
	m.ExpectRollback()
	if got, err := s.LookupMP(t.Context(), sc, snap, "oA"); got != "" || !errors.Is(err, ErrConflict) {
		t.Fatal(got, err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyUnionID(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // mock
	svc := NewService(NewRepository(db, nil), nil, nil, nil)
	for _, tc := range []struct {
		allowed, failed bool
		version         int
		want            error
	}{{true, false, 7, nil}, {true, true, 7, ErrUpstream}, {false, false, 7, ErrPermission}, {true, false, 8, ErrChanged}} {
		m.ExpectQuery("SELECT .*FROM authorizer").WillReturnRows(sqlmock.NewRows([]string{"tenant", "bound", "allowed", "prior", "ownership", "version", "state", "target", "failed", "action", "previous", "name"}).AddRow(1, time.UnixMicro(100), tc.allowed, 1, "100", tc.version, "bound", "A", tc.failed, "", "", ""))
		if err := svc.VerifyUnionID(t.Context(), Scope{1, "wxA", "100"}, Snapshot{"bound", "7", "A"}); !errors.Is(err, tc.want) {
			t.Fatal(err)
		}
	}
}
