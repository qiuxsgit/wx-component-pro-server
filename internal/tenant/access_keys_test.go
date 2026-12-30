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
	m.ExpectQuery("SELECT .*k.allow_unionid.*LEFT JOIN").WithArgs(17).WillReturnRows(sqlmock.NewRows(strings.Fields("id name key expires revoked created version allow login mp sub tpl app")).AddRow(5, "name", "ak_test", nil, nil, time.Now(), 3, true, true, true, false, true, "wxA"))
	keys, err := repo.ListAccessKeys(t.Context(), 17)
	if err != nil || len(keys) != 1 || !keys[0].AllowUnionID || !keys[0].AllowCode2Session || !keys[0].AllowSubscribeSend || keys[0].AllowOASubscribeSend || !keys[0].AllowOATemplateSend {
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
	for kind, cond := range map[string]string{
		"mp_subscribe": "allow_subscribe_send=1 AND a.account_type=2",
		"oa_subscribe": "allow_oa_subscribe_send=1 AND a.account_type=1 AND a.service_type=2",
		"oa_template":  "allow_oa_template_send=1 AND a.account_type=1 AND a.service_type=2",
	} {
		for _, state := range []string{"missing", "expired", "active"} {
			rows := sqlmock.NewRows(strings.Fields("id tenant secret expiry"))
			if state == "active" {
				rows.AddRow(5, 17, "sealed", nil)
			}
			if state == "expired" {
				rows.AddRow(5, 17, "sealed", time.Now().Add(-time.Hour))
			}
			m.ExpectQuery("SELECT .*a.tenant_id=k.tenant_id AND a.auth_status=1.*k.revoked_at IS NULL.*"+cond).WithArgs(StatusActive, "ak", "wxA", "wxA").WillReturnRows(rows)
			id, tid, enc, err := repo.CheckMessageKey(ctx, "ak", "wxA", kind)
			if state == "active" && (err != nil || id != 5 || tid != 17 || enc != "sealed") || state != "active" && !errors.Is(err, ErrForbidden) {
				t.Fatal(kind, state, err)
			}
		}
	}
	m.ExpectQuery("SELECT .*k.revoked_at IS NULL").WithArgs(StatusActive, "ak", "wxA", "wxA").WillReturnRows(sqlmock.NewRows(strings.Fields("id tenant secret expiry")).AddRow(5, 17, "sealed", nil))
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
			m.ExpectQuery(tc.pattern).WithArgs(17, 7, "wxA", "wxA").WillReturnRows(rows())
			err := tc.check(v)
			if v == "12345" {
				if err != nil {
					t.Fatal(err)
				}
				continue
			}
			allowed := err == nil
			wechatCalls := 0
			if allowed {
				wechatCalls++
			}
			if allowed || wechatCalls != 0 {
				t.Fatal("目标归属变更后仍可发送")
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
