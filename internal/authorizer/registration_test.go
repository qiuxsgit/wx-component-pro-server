package authorizer_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func TestRegistrationSupplementalClaim(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"permission", authorizer.ErrRegistrationScope},
		{"missing credentials", authorizer.ErrRegistrationScope},
		{"missing profile", authorizer.ErrRegistrationScope},
		{"unknown type", authorizer.ErrRegistrationScope},
		{"official account", authorizer.ErrRegistrationScope},
		{"stale other owner", authorizer.ErrOwnedByOther},
		{"verified", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, m, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close() //nolint:errcheck // sqlmock
			const app = "wxregistered"
			scope := authorizer.RegistrationScope{TenantID: 9, AccountID: 8, SessionVersion: 3, RequireAuthorization: true}
			m.ExpectBegin()
			m.ExpectQuery("SELECT status FROM tenant WHERE id=.* FOR UPDATE").WithArgs(9).WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow(1))
			permissions := sqlmock.NewRows([]string{"id"})
			if tc.name != "permission" {
				permissions.AddRow(9)
			}
			m.ExpectQuery("SELECT t.id FROM tenant t .*JOIN tenant_member .*JOIN account .*JOIN tenant_role_permission .*JOIN tenant_role_permission .*FOR UPDATE").WithArgs(8, 3, tenantperm.MPRegistrationManage, tenantperm.AuthorizerAuthorize, 9, tenantperm.RoleOwner, tenantperm.RoleAdmin, true).WillReturnRows(permissions)
			if tc.name != "permission" {
				profile := sqlmock.NewRows(strings.Fields("tenant_id stale auth_status account_type bound_at"))
				switch tc.name {
				case "missing profile":
				case "official account":
					profile.AddRow(nil, false, 1, 1, nil)
				case "unknown type":
					profile.AddRow(nil, false, 1, 0, nil)
				case "stale other owner":
					profile.AddRow(10, true, 1, 2, nil)
				default:
					profile.AddRow(nil, false, 1, 2, nil)
				}
				m.ExpectQuery("SELECT tenant_id, COALESCE.* FROM authorizer WHERE appid=.*FOR UPDATE").WithArgs(app, app).WillReturnRows(profile)
				if tc.name == "missing credentials" || tc.name == "stale other owner" || tc.name == "verified" {
					token := sqlmock.NewRows([]string{"id"})
					if tc.name != "missing credentials" {
						token.AddRow(4)
					}
					m.ExpectQuery("SELECT id FROM authorizer_token WHERE authorizer_appid=.*refresh_token<>'' FOR UPDATE").WithArgs(app, app).WillReturnRows(token)
				}
			}
			if tc.name == "stale other owner" || tc.name == "verified" {
				m.ExpectQuery("FROM mp_filing_application WHERE active_appid=.*FOR UPDATE").WithArgs(app).WillReturnRows(sqlmock.NewRows([]string{"tenant_id"}))
			}
			if tc.want != nil {
				m.ExpectRollback()
			} else {
				m.ExpectExec("UPDATE authorizer SET tenant_id=").WithArgs(9, sqlmock.AnyArg(), sqlmock.AnyArg(), 2, app).WillReturnResult(sqlmock.NewResult(0, 1))
				m.ExpectExec("UPDATE mp_registration_attempt SET status='succeeded'").WithArgs(sqlmock.AnyArg(), app, 9).WillReturnResult(sqlmock.NewResult(0, 1))
				m.ExpectCommit()
			}
			_, err = authorizer.NewRepository(db, nil).ClaimRegisteredMiniProgram(t.Context(), app, scope)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
			if err = m.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
