// Package mcpgrant stores the two independent MCP issuers' action grants.
package mcpgrant

import (
	"context"
	"database/sql"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
)

const (
	Personal = "personal"
	Platform = "platform"
)

type Resource struct {
	Type string
	Key  string
}

type Queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// Features loads the grants of a token list in a single query. A token ID is
// only unique within its issuer.
func Features(ctx context.Context, q Queryer, kind string, ids []int64) (map[int64][]string, error) {
	out := make(map[int64][]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 1, len(ids)+1)
	args[0] = kind
	for _, id := range ids {
		args = append(args, id)
		out[id] = []string{}
	}
	rows, err := q.QueryContext(ctx, "SELECT token_id,permission_key FROM mcp_function_grant WHERE token_kind=? AND token_id IN (?"+strings.Repeat(",?", len(ids)-1)+") ORDER BY token_id,permission_key", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	for rows.Next() {
		var id int64
		var f string
		if err = rows.Scan(&id, &f); err != nil {
			return nil, err
		}
		out[id] = append(out[id], f)
	}
	return out, rows.Err()
}

// SaveFeatures runs after the owning token row has been inserted or locked
// and version-checked. Unchanged grants keep their IDs.
func SaveFeatures(ctx context.Context, tx *sql.Tx, ids *idgen.Generator, kind string, tokenID int64, features []string) error {
	previous, err := Features(ctx, tx, kind, []int64{tokenID})
	if err != nil {
		return err
	}
	removed, added := difference(previous[tokenID], features)
	for _, f := range removed {
		if _, err := tx.ExecContext(ctx, "DELETE FROM mcp_function_grant WHERE token_kind=? AND token_id=? AND permission_key=?", kind, tokenID, f); err != nil {
			return err
		}
	}
	for _, f := range added {
		if err := ids.Insert(ctx, "mcp_function_grant", func(id int64) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO mcp_function_grant(id,token_kind,token_id,permission_key) VALUES(?,?,?,?)", id, kind, tokenID, f)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

// Only workspace tokens carry project and authorizer restrictions.
func Resources(ctx context.Context, q Queryer, ids []int64) (map[int64][]Resource, error) {
	out := make(map[int64][]Resource, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for n, id := range ids {
		args[n] = id
	}
	rows, err := q.QueryContext(ctx, "SELECT token_id,resource_type,resource_key FROM mcp_project_grant WHERE token_id IN (?"+strings.Repeat(",?", len(ids)-1)+") ORDER BY token_id,resource_type,resource_key", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	for rows.Next() {
		var id int64
		var r Resource
		if err = rows.Scan(&id, &r.Type, &r.Key); err != nil {
			return nil, err
		}
		out[id] = append(out[id], r)
	}
	return out, rows.Err()
}

func SaveResources(ctx context.Context, tx *sql.Tx, ids *idgen.Generator, tokenID int64, resources []Resource) error {
	previous, err := Resources(ctx, tx, []int64{tokenID})
	if err != nil {
		return err
	}
	removed, added := difference(previous[tokenID], resources)
	for _, r := range removed {
		if _, err := tx.ExecContext(ctx, "DELETE FROM mcp_project_grant WHERE token_id=? AND resource_type=? AND resource_key=?", tokenID, r.Type, r.Key); err != nil {
			return err
		}
	}
	for _, r := range added {
		if err := ids.Insert(ctx, "mcp_project_grant", func(id int64) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO mcp_project_grant(id,token_id,resource_type,resource_key) VALUES(?,?,?,?)", id, tokenID, r.Type, r.Key)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func difference[T comparable](current, requested []T) (removed, added []T) {
	next := make(map[T]bool, len(requested))
	for _, v := range requested {
		next[v] = true
	}
	for _, v := range current {
		if !next[v] {
			removed = append(removed, v)
		}
		delete(next, v)
	}
	for _, v := range requested {
		if next[v] {
			added = append(added, v)
			delete(next, v)
		}
	}
	return removed, added
}
