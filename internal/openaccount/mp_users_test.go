package openaccount

import (
	"errors"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
)

func TestMPLogin(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // mock
	r := NewRepository(db, idgen.New(cache.NewLocal(), 1, 1))
	sc := Scope{1, "wxA", "100"}
	lock := func(owner int, failed bool) {
		m.ExpectBegin()
		m.ExpectQuery("SELECT .*a.account_type=2 FOR SHARE").WithArgs("wxA", "wxA", "wxA").WillReturnRows(sqlmock.NewRows(strings.Fields("tenant bound allowed prior ownership version state target failed action previous name")).AddRow(owner, time.UnixMicro(100), 1, owner, "100", 7, "bound", "A", failed, "", "", ""))
	}
	lock(2, false)
	m.ExpectRollback()
	if !errors.Is(r.RecordMPLogin(t.Context(), sc, "oA"), ErrChanged) {
		t.Fatal("stale owner")
	}
	for _, mode := range []string{"first", "again", "race"} {
		lock(1, false)
		rows := sqlmock.NewRows([]string{"id"})
		if mode == "again" {
			rows.AddRow(10)
		}
		m.ExpectQuery("SELECT id FROM mp_login_user").WithArgs(1, "wxA", "100", "oA").WillReturnRows(rows)
		if mode != "again" {
			insert := m.ExpectExec("INSERT INTO mp_login_user").WithArgs(sqlmock.AnyArg(), 1, "wxA", "100", "oA", sqlmock.AnyArg(), sqlmock.AnyArg())
			if mode == "race" {
				insert.WillReturnError(&mysql.MySQLError{Number: 1062, Message: "uk_mp_login_user"})
				m.ExpectRollback()
				lock(1, false)
				m.ExpectQuery("SELECT id FROM mp_login_user").WithArgs(1, "wxA", "100", "oA").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(10))
			} else {
				insert.WillReturnResult(sqlmock.NewResult(1, 1))
			}
		}
		if mode != "first" {
			m.ExpectExec("UPDATE mp_login_user SET exchange_count=exchange_count\\+1").WillReturnResult(sqlmock.NewResult(0, 1))
		}
		m.ExpectCommit()
		if err := r.RecordMPLogin(t.Context(), sc, "oA"); err != nil {
			t.Fatal(mode, err)
		}
	}
	for _, failed := range []bool{false, true} {
		lock(1, failed)
		uid, version := "uA", "7"
		if failed {
			uid, version = "", "0"
		}
		m.ExpectQuery("SELECT COUNT.*FROM mp_login_user.*openid=\\?").WithArgs(1, "wxA", "100", "oA").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
		m.ExpectQuery("SELECT .*LEFT JOIN mp_union_identity.*conflict=0.*ORDER BY .*last_seen_at DESC.*openid").WithArgs(version, 1, "wxA", "100", "oA", 20, 0).WillReturnRows(sqlmock.NewRows(strings.Fields("oid uid first last n")).AddRow("oA", uid, time.Now(), time.Now(), 3))
		m.ExpectCommit()
		got, err := r.ListMPUsers(t.Context(), sc, "oA", 1, 20)
		if err != nil || got.Total != 1 || len(got.Items) != 1 || got.Items[0].UnionID != uid || got.Items[0].ExchangeCount != 3 {
			t.Fatal(got, err)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
