package mcp

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func TestIssueRollsBackWhenSavingGrantFails(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	service := NewTokenService(NewTokenRepository(db, idgen.New(cache.NewLocal(), 1, 1)))
	failure := errors.New("grant unavailable")
	mock.ExpectBegin()
	mock.ExpectExec("INSERT INTO mcp_tokens\\(id,token_hash,label,fingerprint,created_by,created_at,expires_at,updated_at\\)").WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("platform", int64(1)).WillReturnRows(sqlmock.NewRows([]string{"token_id", "permission_key"}))
	mock.ExpectExec("INSERT INTO mcp_function_grant").WithArgs(int64(1), "platform", int64(1), readAI).WillReturnError(failure)
	mock.ExpectRollback()
	token, err := service.IssueToken(t.Context(), 23, TokenInput{Label: "fixture", Permissions: []string{readAI}})
	if !errors.Is(err, failure) || token.Secret != "" {
		t.Fatalf("unexpected issue outcome %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticateFetchesCurrentGrantsByIssuer(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	service := NewTokenService(NewTokenRepository(db, nil))
	secret, _, err := newTokenSecret()
	if err != nil {
		t.Fatal(err)
	}
	for _, keys := range [][]string{{readAI, writeAI}, {readCallbacks}, {}} {
		mock.ExpectBegin()
		mock.ExpectQuery("SELECT t.id,t.created_by,t.ver FROM mcp_tokens t JOIN admin_user .*FOR UPDATE").WillReturnRows(sqlmock.NewRows([]string{"id", "created_by", "ver"}).AddRow(71, 2, 4))
		rows := sqlmock.NewRows([]string{"token_id", "permission_key"})
		for _, key := range keys {
			rows.AddRow(71, key)
		}
		mock.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("platform", int64(71)).WillReturnRows(rows)
		mock.ExpectExec("UPDATE mcp_tokens SET last_used_at").WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectCommit()
		identity, err := service.Authenticate(t.Context(), secret)
		if err != nil || identity.Version != 4 || !slices.Equal(identity.Permissions, keys) {
			t.Fatalf("wanted %v got %v %v", keys, identity, err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAuditTokenListReturnsOnlySafeMetadataAndKeys(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // SQL mock.
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT id,label,fingerprint,ver,created_by,created_at,expires_at,last_used_at,revoked_at FROM mcp_tokens .* LIMIT").WithArgs(31, 0).WillReturnRows(
		sqlmock.NewRows(strings.Split(tokenColumns, ",")).AddRow(71, "private-label", "f0af", 2, 23, time.Now(), nil, nil, nil))
	mock.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("platform", int64(71)).WillReturnRows(sqlmock.NewRows([]string{"token_id", "permission_key"}).AddRow(71, "callback.read"))
	mock.ExpectRollback()
	for _, d := range platformTools(nil, nil, db, nil) {
		if d.name != "list_mcp_tokens" {
			continue
		}
		out, err := d.run(t.Context(), json.RawMessage(`{}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(out)
		if err != nil || !strings.Contains(string(raw), `"permissions":["callback.read"]`) || strings.Contains(string(raw), "private-label") {
			t.Fatalf("unsafe audit projection: %s %v", raw, err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
