package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcpgrant"
)

func grantMigrationIDs(ctx context.Context) (*idgen.Generator, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	if cfg.Cache.Type != "redis" {
		return nil, errors.New("迁移存量 MCP 授权需要 MC_TYPE=redis")
	}
	mc, err := cache.New(ctx, cfg.Cache)
	if err != nil {
		return nil, err
	}
	return idgen.New(mc, cfg.IDGen.Offset, cfg.IDGen.Step), nil
}

// This is a frozen map of pre-migration permission bits. Never derive old
// token permissions from the current tool registry.
func legacyPlatformFeatures(mask int64) ([]string, error) {
	bits := [...][]string{
		{"ai.read", "pricing.read", "image.read"},
		{"ai.write", "pricing.write", "image.write"},
		{"ai.delete"}, nil, // 8 was reserved.
		{"ai.read"}, {"ai.write"}, {"pricing.read"}, {"pricing.write"}, {"image.read"}, {"image.write"},
		{"ai.diagnose"}, {"platform.read"}, {"customer.read"}, {"authorizer.read"}, {"callback.read"},
		{"token.read"}, {"cost.read"}, {"system.read"}, {"mcp.audit"},
		{"refresh_component_token"}, {"refresh_authorizer_token"}, {"create_tenant"}, {"update_tenant"},
		{"test_file_storage"}, {"update_public_site"}, {"restore_ai_prompt_version"}, {"test_ai_agent"},
		{"replay_callback_event"}, {"set_tenant_status"}, {"change_authorizer_ownership"},
		{"adjust_tenant_credits"}, {"reconcile_ai_usage"}, {"update_system_setting"},
	}
	if mask>>len(bits) != 0 {
		return nil, errors.New("平台令牌包含未识别的权限位")
	}
	var features []string
	for i, keys := range bits {
		if mask&(1<<i) == 0 {
			continue
		}
		for _, key := range keys {
			if !slices.Contains(features, key) {
				features = append(features, key)
			}
		}
	}
	return features, nil
}

func legacyPersonalGrants(all, write bool, projects, scope []byte) ([]string, []mcpgrant.Resource, error) {
	var old struct {
		Grants []string `json:"grants"`
		AppIDs []string `json:"appids"`
	}
	// Only SQL NULL used can_write. An explicit empty grants array grants nothing.
	if scope == nil {
		old.Grants = []string{"project.read"}
		if write {
			old.Grants = append(old.Grants, "project.edit", "project.delete")
		}
	} else if err := json.Unmarshal(scope, &old); err != nil {
		return nil, nil, err
	}
	var resources []mcpgrant.Resource
	if all {
		resources = append(resources, mcpgrant.Resource{Type: "project", Key: "*"})
	} else if projects != nil {
		var projectIDs []string
		if err := json.Unmarshal(projects, &projectIDs); err != nil {
			return nil, nil, err
		}
		for _, key := range projectIDs {
			id, err := strconv.ParseInt(key, 10, 64)
			if err != nil || id < 1 || strconv.FormatInt(id, 10) != key {
				return nil, nil, errors.New("旧令牌项目 ID 无效")
			}
			resources = append(resources, mcpgrant.Resource{Type: "project", Key: key})
		}
	}
	for _, key := range old.AppIDs {
		resources = append(resources, mcpgrant.Resource{Type: "authorizer", Key: key})
	}
	return old.Grants, resources, nil
}

type legacyMCPToken struct {
	kind string
	id   int64
}

func migrateMCPGrants(ctx context.Context, db *sql.DB, loadIDs func(context.Context) (*idgen.Generator, error)) error {
	var personal, scope, platform bool
	err := db.QueryRowContext(ctx, `SELECT COUNT(IF(column_name='project_ids',1,NULL)),COUNT(IF(column_name='access_scope',1,NULL)),
		COUNT(IF(column_name='permissions',1,NULL)) FROM information_schema.columns WHERE table_schema=DATABASE()
		AND ((table_name='project_mcp_token' AND column_name IN ('project_ids','access_scope'))
		OR (table_name='mcp_tokens' AND column_name='permissions'))`).Scan(&personal, &scope, &platform)
	if err != nil {
		return err
	}
	var queries []string
	if personal {
		q := "SELECT 'personal',id FROM project_mcp_token WHERE project_ids IS NOT NULL"
		if scope {
			q += " OR access_scope IS NOT NULL"
		}
		queries = append(queries, q)
	}
	if platform {
		queries = append(queries, "SELECT 'platform',id FROM mcp_tokens WHERE permissions IS NOT NULL")
	}
	if len(queries) == 0 {
		return nil
	}
	rows, err := db.QueryContext(ctx, strings.Join(queries, " UNION ALL "))
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // rows.Err covers iteration errors.
	var tokens []legacyMCPToken
	for rows.Next() {
		var t legacyMCPToken
		if err := rows.Scan(&t.kind, &t.id); err != nil {
			return err
		}
		tokens = append(tokens, t)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(tokens) == 0 {
		return nil
	}
	ids, err := loadIDs(ctx)
	if err != nil {
		return err
	}
	for _, t := range tokens {
		if err := t.migrate(ctx, db, ids, scope); err != nil {
			return fmt.Errorf("迁移 %s MCP 令牌 %d: %w", t.kind, t.id, err)
		}
	}
	return nil
}

// Lock and re-read each candidate. Clearing the old columns in this transaction
// is the completion marker, including for tokens with no granted features.
func (t legacyMCPToken) migrate(ctx context.Context, db *sql.DB, ids *idgen.Generator, hasScope bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // No-op after commit.
	var features []string
	var resources []mcpgrant.Resource
	var clear string
	if t.kind == mcpgrant.Personal {
		column := "NULL"
		clear = "UPDATE project_mcp_token SET project_ids=NULL,all_projects=0,can_write=0"
		if hasScope {
			column = "access_scope"
			clear += ",access_scope=NULL"
		}
		var all, write bool
		var projects, scope []byte
		err = tx.QueryRowContext(ctx, "SELECT all_projects,can_write,project_ids,"+column+" FROM project_mcp_token WHERE id=? FOR UPDATE", t.id).Scan(&all, &write, &projects, &scope)
		if errors.Is(err, sql.ErrNoRows) || err == nil && projects == nil && scope == nil {
			return nil
		}
		if err != nil {
			return err
		}
		features, resources, err = legacyPersonalGrants(all, write, projects, scope)
	} else {
		clear = "UPDATE mcp_tokens SET permissions=NULL"
		var mask sql.NullInt64
		err = tx.QueryRowContext(ctx, "SELECT permissions FROM mcp_tokens WHERE id=? FOR UPDATE", t.id).Scan(&mask)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !mask.Valid {
			return nil
		}
		if err != nil {
			return err
		}
		features, err = legacyPlatformFeatures(mask.Int64)
	}
	if err != nil {
		return err
	}
	if err = mcpgrant.SaveFeatures(ctx, tx, ids, t.kind, t.id, features); err != nil {
		return err
	}
	if t.kind == mcpgrant.Personal {
		if err = mcpgrant.SaveResources(ctx, tx, ids, t.id, resources); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, clear+" WHERE id=?", t.id); err != nil {
		return err
	}
	return tx.Commit()
}
