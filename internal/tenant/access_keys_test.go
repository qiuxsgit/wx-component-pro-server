package tenant

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestUnionIDAccessKey(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // mock
	repo := NewRepository(db, nil)
	if (AccessKeyConfig{}).AllowUnionID {
		t.Fatal("must opt in")
	}
	m.ExpectQuery("SELECT .*k.allow_unionid.*LEFT JOIN").WithArgs(17).WillReturnRows(sqlmock.NewRows(strings.Fields("id name key expires revoked created version allow login app")).AddRow(5, "name", "ak_test", nil, nil, time.Now(), 3, true, true, "wxA"))
	keys, err := repo.ListAccessKeys(t.Context(), 17)
	if err != nil || len(keys) != 1 || !keys[0].AllowUnionID || !keys[0].AllowCode2Session {
		t.Fatal(keys, err)
	}
	for _, expiry := range []*time.Time{nil, new(time.Time)} {
		m.ExpectQuery("SELECT .*k.tenant_id.*CAST.*k.allow_unionid=1").WithArgs(StatusActive, "ak_test", "wxA", "wxA").WillReturnRows(sqlmock.NewRows(strings.Fields("id tenant secret expiry")).AddRow(5, 17, "sealed", expiry))
		id, tid, enc, err := repo.CheckUnionIDKey(t.Context(), "ak_test", "wxA")
		if expiry == nil && (id != 5 || tid != 17 || enc != "sealed" || err != nil) || expiry != nil && !errors.Is(err, ErrForbidden) {
			t.Fatal(id, tid, err)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCode2SessionKey(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // mock
	if (AccessKeyConfig{}).AllowCode2Session {
		t.Fatal("must opt in")
	}
	repo := NewRepository(db, nil)
	for _, allowed := range []bool{false, true} {
		rows := sqlmock.NewRows(strings.Fields("id tenant secret expiry"))
		if allowed {
			rows.AddRow(5, 17, "sealed", nil)
		}
		m.ExpectQuery("SELECT .*k.revoked_at IS NULL.*k.allow_code2session=1 AND a.account_type=2").WithArgs(StatusActive, "ak_test", "wxA", "wxA").WillReturnRows(rows)
		id, tid, enc, err := repo.CheckCode2SessionKey(t.Context(), "ak_test", "wxA")
		if allowed && (err != nil || id != 5 || tid != 17 || enc != "sealed") || !allowed && !errors.Is(err, ErrForbidden) {
			t.Fatal(id, tid, err)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
