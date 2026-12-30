package tenant

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func keyActionRows() *sqlmock.Rows {
	return sqlmock.NewRows(strings.Fields("id tenant secret type enabled union login mp sub tpl code doc"))
}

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
	m.ExpectQuery("SELECT .*k.allow_unionid.*LEFT JOIN").WithArgs(17).WillReturnRows(sqlmock.NewRows(strings.Fields("id name key expires revoked created version allow login mp sub tpl app")).AddRow(5, "name", "ak_test", nil, nil, time.Now(), 3, true, true, true, false, true, "wxA"))
	keys, err := repo.ListAccessKeys(t.Context(), 17)
	if err != nil || len(keys) != 1 || !keys[0].AllowUnionID || !keys[0].AllowCode2Session || !keys[0].AllowSubscribeSend || keys[0].AllowOASubscribeSend || !keys[0].AllowOATemplateSend {
		t.Fatal(keys, err)
	}
	for _, allowed := range []bool{false, true} {
		rows := keyActionRows().AddRow(5, 17, "sealed", 2, false, allowed, false, false, false, false, nil, nil)
		m.ExpectQuery("SELECT .*k.tenant_id.*CAST.*k.expires_at>").WithArgs("ak_test", "wxA", "wxA", sqlmock.AnyArg()).WillReturnRows(rows)
		id, tid, enc, err := repo.CheckUnionIDKey(t.Context(), "ak_test", "wxA")
		if allowed && (id != 5 || tid != 17 || enc != "sealed" || err != nil) || !allowed && !errors.Is(err, ErrForbidden) {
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
		rows := keyActionRows().AddRow(5, 17, "sealed", 2, false, false, allowed, false, false, false, nil, nil)
		m.ExpectQuery("SELECT .*k.revoked_at IS NULL.*a.tenant_bound_at IS NOT NULL").WithArgs("ak_test", "wxA", "wxA", sqlmock.AnyArg()).WillReturnRows(rows)
		id, tid, enc, err := repo.CheckCode2SessionKey(t.Context(), "ak_test", "wxA")
		if allowed && (err != nil || id != 5 || tid != 17 || enc != "sealed") || !allowed && !errors.Is(err, ErrForbidden) {
			t.Fatal(id, tid, err)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMessageKeyScope(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // mock
	repo := NewRepository(db, nil)
	ctx := t.Context()
	for _, kind := range []string{"", "code2session", "unionid", "unknown"} {
		if _, _, _, err := repo.CheckMessageKey(ctx, "ak", "wxA", kind); !errors.Is(err, ErrForbidden) {
			t.Fatal(kind, err)
		}
	}
	for _, kind := range []string{"mp_subscribe", "oa_subscribe", "oa_template"} {
		typ, cond := 2, "a.tenant_bound_at IS NOT NULL"
		if kind != "mp_subscribe" {
			typ, cond = 1, cond+" AND a.service_type=2 AND JSON_EXTRACT"
		}
		for _, state := range []string{"missing", "disabled", "active"} {
			rows := keyActionRows()
			if state != "missing" {
				on := state == "active"
				rows.AddRow(5, 17, "sealed", typ, false, false, false, on && kind == "mp_subscribe", on && kind == "oa_subscribe", on && kind == "oa_template", nil, nil)
			}
			m.ExpectQuery("SELECT .*a.tenant_id=k.tenant_id AND a.auth_status=1.*k.revoked_at IS NULL.*k.expires_at>.*"+cond).WithArgs("ak", "wxA", "wxA", sqlmock.AnyArg()).WillReturnRows(rows)
			id, tid, enc, err := repo.CheckMessageKey(ctx, "ak", "wxA", kind)
			if state == "active" && (err != nil || id != 5 || tid != 17 || enc != "sealed") || state != "active" && !errors.Is(err, ErrForbidden) {
				t.Fatal(kind, state, err)
			}
		}
	}
	m.ExpectQuery("SELECT .*k.revoked_at IS NULL").WithArgs("ak", "wxA", "wxA", sqlmock.AnyArg()).WillReturnRows(keyActionRows().AddRow(5, 17, "sealed", 2, false, false, false, false, false, false, nil, nil))
	if id, _, err := repo.CheckAccessKey(ctx, "ak", "wxA"); err != nil || id != 5 {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMessageTargetScope(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // mock
	repo := NewRepository(db, nil)
	ctx := t.Context()
	bound := time.UnixMicro(12345)
	rows := func() *sqlmock.Rows {
		return sqlmock.NewRows(strings.Fields("appid name bound")).AddRow("wxA", "name", bound)
	}
	member := "SELECT .*a.account_type=2.*a.auth_status=1.*tenant_member.*member_authorizer"
	if _, err := repo.ListMessageTargets(ctx, 17, 0); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	m.ExpectQuery(member).WithArgs(17, 7).WillReturnRows(rows())
	targets, err := repo.ListMessageTargets(ctx, 17, 7)
	if err != nil || len(targets) != 1 || targets[0].Ownership != "12345" {
		t.Fatal(targets, err)
	}
	for _, tc := range []struct {
		pattern string
		check   func(string) error
	}{
		{member, func(v string) error { return repo.CheckMessageTarget(ctx, 17, 7, "wxA", v) }},
		{"SELECT .*admin_user", func(v string) error { return repo.CheckPlatformMessageTarget(ctx, 17, 7, "wxA", v) }},
		{"SELECT .*tenant_access_key.*access_key_authorizer.*revoked_at.*expires_at", func(v string) error { return repo.CheckKeyMessageTarget(ctx, 17, 7, "wxA", v) }},
	} {
		for _, v := range []string{"12345", "12344"} {
			query := m.ExpectQuery(tc.pattern)
			if strings.Contains(tc.pattern, "tenant_access_key") {
				query.WithArgs(17, 7, sqlmock.AnyArg(), "wxA", "wxA")
			} else {
				query.WithArgs(17, 7, "wxA", "wxA")
			}
			query.WillReturnRows(rows())
			err := tc.check(v)
			if v == "12345" {
				if err != nil {
					t.Fatal(err)
				}
				continue
			}
			if !errors.Is(err, ErrForbidden) {
				t.Fatal(err)
			}
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
