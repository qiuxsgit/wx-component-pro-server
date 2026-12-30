package main

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcpgrant"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestLegacyPlatformFeatures(t *testing.T) {
	for _, tc := range []struct {
		mask int64
		want []string
	}{
		{0, nil}, {8, nil},
		{1, []string{"ai.read", "pricing.read", "image.read"}},
		{2, []string{"ai.write", "pricing.write", "image.write"}},
		{4, []string{"ai.delete"}},
		{1 | 16 | 64 | 256, []string{"ai.read", "pricing.read", "image.read"}},
		{1024 | 2048 | 8192 | 262144, []string{"ai.diagnose", "platform.read", "authorizer.read", "mcp.audit"}},
		{1<<19 | 1<<22 | 1<<32, []string{"refresh_component_token", "update_tenant", "update_system_setting"}},
	} {
		got, err := legacyPlatformFeatures(tc.mask)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("mask %d got %v, %v", tc.mask, got, err)
		}
	}
	if _, err := legacyPlatformFeatures(1 << 40); err == nil {
		t.Fatal("unknown permissions would be lost")
	}
}

func TestLegacyPersonalGrants(t *testing.T) {
	features, resources, err := legacyPersonalGrants(false, true, []byte(`["9007199254740993"]`), nil)
	if err != nil || !slices.Equal(features, []string{"project.read", "project.edit", "project.delete"}) || !slices.Equal(resources, []mcpgrant.Resource{{Type: "project", Key: "9007199254740993"}}) {
		t.Fatal(features, resources, err)
	}
	features, resources, err = legacyPersonalGrants(true, false, []byte(`[]`), nil)
	if err != nil || !slices.Equal(features, []string{"project.read"}) || !slices.Equal(resources, []mcpgrant.Resource{{Type: "project", Key: "*"}}) {
		t.Fatal(features, resources, err)
	}
	features, resources, err = legacyPersonalGrants(false, true, []byte(`[]`), []byte(`{"grants":[],"appids":[]}`))
	if err != nil || len(features) != 0 || len(resources) != 0 {
		t.Fatal("empty scope inherited old grants", features, resources, err)
	}
	features, resources, err = legacyPersonalGrants(false, true, []byte(`["3"]`), []byte(`{"grants":["project.read","oa.read"],"appids":["wxA"]}`))
	if err != nil || !slices.Equal(features, []string{"project.read", "oa.read"}) || !slices.Equal(resources, []mcpgrant.Resource{{Type: "project", Key: "3"}, {Type: "authorizer", Key: "wxA"}}) {
		t.Fatal(features, resources, err)
	}
	if _, _, err = legacyPersonalGrants(false, false, []byte(`["*"]`), nil); err == nil {
		t.Fatal("invalid ID promoted to wildcard")
	}
}

func mockGrantDB(t *testing.T) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		_ = db.Close()
	})
	return db, m
}

func expectLegacyColumns(m sqlmock.Sqlmock, personal, scope, platform bool) {
	m.ExpectQuery("SELECT .*information_schema.columns").WillReturnRows(sqlmock.NewRows([]string{"project_ids", "access_scope", "permissions"}).AddRow(personal, scope, platform))
}

func TestGrantMigrationSkipsAbsentColumnsAndEmptyTables(t *testing.T) {
	db, m := mockGrantDB(t)
	noRedis := func(context.Context) (*idgen.Generator, error) {
		t.Fatal("unnecessary Redis initialization")
		return nil, nil
	}
	expectLegacyColumns(m, false, false, false)
	if err := migrateMCPGrants(t.Context(), db, noRedis); err != nil {
		t.Fatal(err)
	}
	expectLegacyColumns(m, true, false, true)
	m.ExpectQuery("SELECT 'personal',id FROM project_mcp_token WHERE project_ids IS NOT NULL UNION ALL SELECT 'platform',id FROM mcp_tokens WHERE permissions IS NOT NULL").WillReturnRows(sqlmock.NewRows([]string{"kind", "id"}))
	if err := migrateMCPGrants(t.Context(), db, noRedis); err != nil {
		t.Fatal(err)
	}
}

func TestGrantMigrationLocksRowsAndClearsOnlyLegacyFields(t *testing.T) {
	db, m := mockGrantDB(t)
	expectLegacyColumns(m, true, true, true)
	m.ExpectQuery("SELECT 'personal',id FROM project_mcp_token WHERE project_ids IS NOT NULL OR access_scope IS NOT NULL UNION ALL").WillReturnRows(sqlmock.NewRows([]string{"kind", "id"}).AddRow("personal", 7).AddRow("platform", 7))
	m.ExpectBegin()
	m.ExpectQuery("SELECT all_projects,can_write,project_ids,access_scope FROM project_mcp_token WHERE id=.+ FOR UPDATE").WithArgs(7).WillReturnRows(sqlmock.NewRows([]string{"all", "write", "projects", "scope"}).AddRow(false, true, `[]`, `{"grants":["oa.read"],"appids":["wxA"]}`))
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("personal", 7).WillReturnRows(sqlmock.NewRows([]string{"id", "key"}))
	m.ExpectExec("INSERT INTO mcp_function_grant").WithArgs(1, "personal", 7, "oa.read").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT token_id,resource_type,resource_key FROM mcp_project_grant").WithArgs(7).WillReturnRows(sqlmock.NewRows([]string{"id", "type", "key"}))
	m.ExpectExec("INSERT INTO mcp_project_grant").WithArgs(1, 7, "authorizer", "wxA").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("UPDATE project_mcp_token SET project_ids=NULL,all_projects=0,can_write=0,access_scope=NULL WHERE id=").WithArgs(7).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectCommit()
	m.ExpectBegin()
	m.ExpectQuery("SELECT permissions FROM mcp_tokens WHERE id=.+ FOR UPDATE").WithArgs(7).WillReturnRows(sqlmock.NewRows([]string{"permissions"}).AddRow(4))
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("platform", 7).WillReturnRows(sqlmock.NewRows([]string{"id", "key"}))
	m.ExpectExec("INSERT INTO mcp_function_grant").WithArgs(2, "platform", 7, "ai.delete").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectExec("UPDATE mcp_tokens SET permissions=NULL WHERE id=").WithArgs(7).WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectCommit()
	calls := 0
	err := migrateMCPGrants(t.Context(), db, func(context.Context) (*idgen.Generator, error) {
		calls++
		return idgen.New(cache.NewLocal(), 1, 1), nil
	})
	if err != nil || calls != 1 {
		t.Fatal(calls, err)
	}
}

func TestGrantMigrationAbortsOnWriteFailure(t *testing.T) {
	db, m := mockGrantDB(t)
	expectLegacyColumns(m, true, false, false)
	m.ExpectQuery("SELECT 'personal',id FROM project_mcp_token WHERE project_ids IS NOT NULL$").WillReturnRows(sqlmock.NewRows([]string{"kind", "id"}).AddRow("personal", 1))
	m.ExpectBegin()
	m.ExpectQuery("SELECT all_projects,can_write,project_ids,NULL FROM project_mcp_token WHERE id=.+ FOR UPDATE").WithArgs(1).WillReturnRows(sqlmock.NewRows([]string{"all", "write", "projects", "scope"}).AddRow(true, false, `[]`, nil))
	m.ExpectQuery("SELECT token_id,permission_key FROM mcp_function_grant").WithArgs("personal", 1).WillReturnRows(sqlmock.NewRows([]string{"id", "key"}))
	m.ExpectExec("INSERT INTO mcp_function_grant").WithArgs(1, "personal", 1, "project.read").WillReturnResult(sqlmock.NewResult(0, 1))
	m.ExpectQuery("SELECT token_id,resource_type,resource_key FROM mcp_project_grant").WithArgs(1).WillReturnRows(sqlmock.NewRows([]string{"id", "type", "key"}))
	failure := errors.New("insert failed")
	m.ExpectExec("INSERT INTO mcp_project_grant").WithArgs(1, 1, "project", "*").WillReturnError(failure)
	m.ExpectRollback()
	err := migrateMCPGrants(t.Context(), db, func(context.Context) (*idgen.Generator, error) { return idgen.New(cache.NewLocal(), 1, 1), nil })
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestGrantMigrationConcurrentRetrySkipsClearedRows(t *testing.T) {
	db, m := mockGrantDB(t)
	expectLegacyColumns(m, true, true, true)
	m.ExpectQuery("SELECT 'personal',id FROM project_mcp_token").WillReturnRows(sqlmock.NewRows([]string{"kind", "id"}).AddRow("personal", 42).AddRow("platform", 42))
	m.ExpectBegin()
	m.ExpectQuery("SELECT .* FROM project_mcp_token WHERE id=.+ FOR UPDATE").WithArgs(42).WillReturnRows(sqlmock.NewRows([]string{"all", "write", "projects", "scope"}).AddRow(false, false, nil, nil))
	m.ExpectRollback()
	m.ExpectBegin()
	m.ExpectQuery("SELECT permissions FROM mcp_tokens WHERE id=.+ FOR UPDATE").WithArgs(42).WillReturnRows(sqlmock.NewRows([]string{"permissions"}).AddRow(nil))
	m.ExpectRollback()
	if err := migrateMCPGrants(t.Context(), db, func(context.Context) (*idgen.Generator, error) { return idgen.New(cache.NewLocal(), 1, 1), nil }); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationIDError(t *testing.T) {
	t.Setenv("MC_TYPE", "local")
	t.Setenv("CONFIG_ENCRYPTION_KEY", strings.Repeat("ab", 32))
	_, err := grantMigrationIDs(t.Context())
	if err == nil || !strings.Contains(err.Error(), "MC_TYPE=redis") || strings.Contains(err.Error(), "MCP") {
		t.Fatalf("shared migration ID error: %v", err)
	}
}
