package project

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

func TestSaveAnalyticsProjectScope(t *testing.T) {
	for _, test := range []struct {
		name   string
		grants []string
		key    string
	}{
		{"filter", []string{"mp.analytics", "analytics.project_filter"}, "42"},
		{"all", []string{"mp.analytics", "analytics.project_filter"}, "*"},
		{"shared", []string{"mp.analytics", "analytics.project_filter", "project.read"}, "42"},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, m, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			s := Store{DB: db, IDs: idgen.New(cache.NewLocal(), 1, 1)}
			token := Token{ID: 7, Version: 3, Name: "stats", Grants: test.grants, AllAppIDs: true, All: test.key == "*"}
			if !token.All {
				token.ProjectIDs = []string{test.key}
				m.ExpectQuery("SELECT 1 FROM tenant_member .*project_member").WithArgs(1, 2, "project.read", 42).
					WillReturnRows(sqlmock.NewRows([]string{"ok"}).AddRow(1))
			}
			m.ExpectBegin()
			m.ExpectExec("UPDATE project_mcp_token").WillReturnResult(sqlmock.NewResult(0, 1))
			features := sqlmock.NewRows([]string{"id", "key"})
			for _, grant := range token.Grants {
				features.AddRow(7, grant)
			}
			m.ExpectQuery("SELECT token_id,permission_key").WillReturnRows(features)
			m.ExpectQuery("SELECT token_id,resource_type,resource_key").WillReturnRows(
				sqlmock.NewRows([]string{"id", "type", "key"}).AddRow(7, "authorizer", "*"))
			m.ExpectExec("INSERT INTO mcp_project_grant").WithArgs(1, 7, "project", test.key).WillReturnResult(sqlmock.NewResult(1, 1))
			m.ExpectCommit()
			if _, err = s.SaveToken(t.Context(), Actor{1, 2}, &token); err != nil {
				t.Fatal(err)
			}
			if err = m.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAnalyticsProjects(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := Store{DB: db}
	i := Identity{Actor: Actor{1, 2}, Token: Token{Grants: []string{"mp.analytics", "project.read"}, All: true}}
	if got, err := s.AnalyticsProjects(t.Context(), i); err != nil || len(got) != 0 {
		t.Fatal("project.read should not allow filtering", got, err)
	}
	i.Grants = []string{"mp.analytics", "analytics.project_filter"}
	i.All = false
	if got, err := s.AnalyticsProjects(t.Context(), i); err != nil || len(got) != 0 {
		t.Fatal("empty scope expanded", got, err)
	}
	i.ProjectIDs = []string{"9007199254740993", "42"}
	if i.Allows(42, false) || i.Allows(42, true) {
		t.Fatal("filter granted access to project files")
	}
	const prefix = `SELECT p.id,p.name FROM workspace_project p WHERE p.tenant_id=.*tenant_role_permission.*m.role=1 OR EXISTS.*project_member pm WHERE pm.member_id=m.id AND pm.project_id=p.id\)\)\)`
	m.ExpectQuery(prefix+` AND p.id IN \(\?,\?\) ORDER BY p.name,p.id`).WithArgs(1, 1, 2, "project.read", 9007199254740993, 42).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(9007199254740993, "A"))
	got, err := s.AnalyticsProjects(t.Context(), i)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := json.Marshal(got); err != nil || string(data) != `[{"id":"9007199254740993","name":"A"}]` {
		t.Fatal(string(data), err)
	}
	i.All, i.ProjectIDs = true, nil
	m.ExpectQuery(prefix+" ORDER BY p.name,p.id").WithArgs(1, 1, 2, "project.read").
		WillReturnRows(sqlmock.NewRows([]string{"id", "name"}).AddRow(1, "A").AddRow(2, "B"))
	if got, err = s.AnalyticsProjects(t.Context(), i); err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPersonalTokenRowGrants(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	m.ExpectBegin()
	m.ExpectQuery("SELECT id,name,fingerprint,version,created_at,revoked_at FROM project_mcp_token").WithArgs(1, 2).WillReturnRows(
		sqlmock.NewRows([]string{"id", "name", "fingerprint", "version", "created_at", "revoked_at"}).AddRow(7, "writer", "abc", 2, time.Now(), nil).AddRow(8, "empty", "def", 1, time.Now(), nil))
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("personal", 7, 8).WillReturnRows(sqlmock.NewRows([]string{"id", "key"}).AddRow(7, "project.read").AddRow(7, "oa.read"))
	m.ExpectQuery("SELECT token_id,resource_type,resource_key FROM mcp_project_grant").WithArgs(7, 8).WillReturnRows(sqlmock.NewRows([]string{"id", "type", "key"}).AddRow(7, "authorizer", "wxB").AddRow(7, "authorizer", "wxA").AddRow(7, "project", "*"))
	m.ExpectCommit()
	s := Store{DB: db}
	got, err := s.Tokens(t.Context(), Actor{TenantID: 1, UserID: 2})
	if err != nil || len(got) != 2 || !got[0].All || len(got[0].AppIDs) != 2 || !slices.Contains(got[0].Grants, "oa.read") {
		t.Fatalf("%+v %v", got, err)
	}
	if got[1].Grants == nil || len(got[1].Grants) != 0 || got[1].All || got[1].Allows(1, false) {
		t.Fatal("empty token expanded")
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTokenGrantFailureRollsBackMetadataAndFeatures(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := Store{DB: db, IDs: idgen.New(cache.NewLocal(), 1, 1)}
	m.ExpectBegin()
	m.ExpectExec("UPDATE project_mcp_token SET name=\\?,version=version\\+1").WithArgs("oa", 7, 3, 1, 2).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WillReturnRows(sqlmock.NewRows([]string{"id", "key"}))
	m.ExpectExec("INSERT INTO mcp_function_grant").WithArgs(int64(1), "personal", int64(7), "oa.read").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT token_id,resource_type,resource_key FROM mcp_project_grant").WillReturnRows(sqlmock.NewRows([]string{"id", "type", "key"}))
	fail := errors.New("resource failed")
	m.ExpectExec("INSERT INTO mcp_project_grant").WithArgs(int64(1), int64(7), "authorizer", "wxA").WillReturnError(fail)
	m.ExpectRollback()
	_, err = s.SaveToken(t.Context(), Actor{TenantID: 1, UserID: 2}, &Token{ID: 7, Version: 3, Name: "oa", Grants: []string{"oa.read"}, AppIDs: []string{"wxA"}})
	if !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAllAppIDsAreAnIndependentResource(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	s := Store{DB: db, IDs: idgen.New(cache.NewLocal(), 1, 1)}
	m.ExpectBegin()
	m.ExpectExec("UPDATE project_mcp_token SET name=").WithArgs("oa", 7, 3, 1, 2).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WillReturnRows(sqlmock.NewRows([]string{"id", "key"}).AddRow(7, "oa.read"))
	m.ExpectQuery("SELECT token_id,resource_type,resource_key FROM mcp_project_grant").WillReturnRows(sqlmock.NewRows([]string{"id", "type", "key"}).AddRow(7, "authorizer", "wxA"))
	m.ExpectExec("DELETE FROM mcp_project_grant").WithArgs(7, "authorizer", "wxA").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("INSERT INTO mcp_project_grant").WithArgs(1, 7, "authorizer", "*").WillReturnResult(sqlmock.NewResult(1, 1))
	m.ExpectCommit()
	_, err = s.SaveToken(t.Context(), Actor{TenantID: 1, UserID: 2}, &Token{ID: 7, Version: 3, Name: "oa", Grants: []string{"oa.read"}, AllAppIDs: true})
	if err != nil {
		t.Fatal(err)
	}
	m.ExpectBegin()
	m.ExpectQuery("SELECT id,name,fingerprint").WillReturnRows(sqlmock.NewRows([]string{"id", "name", "fingerprint", "version", "created_at", "revoked_at"}).AddRow(7, "oa", "abc", 4, time.Now(), nil))
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WillReturnRows(sqlmock.NewRows([]string{"id", "key"}).AddRow(7, "oa.read"))
	m.ExpectQuery("SELECT token_id,resource_type,resource_key FROM mcp_project_grant").WillReturnRows(sqlmock.NewRows([]string{"id", "type", "key"}).AddRow(7, "authorizer", "*"))
	m.ExpectCommit()
	list, err := s.Tokens(t.Context(), Actor{TenantID: 1, UserID: 2})
	if err != nil || len(list) != 1 || !list[0].AllAppIDs || list[0].All || len(list[0].AppIDs) != 0 {
		t.Fatal(list, err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
