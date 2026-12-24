// Package project stores workspace reference material shared by the console, MCP and writing assistant.
package project

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

var (
	ErrInput    = errors.New("请检查名称、文件格式和授权范围")
	ErrConflict = errors.New("名称重复或内容已变更，请刷新后核对")
)

type Store struct {
	AuditWrite func(context.Context, *sql.Tx) error
	DB         *sql.DB
	IDs        *idgen.Generator
	Storage    func(context.Context) (*filestorage.Service, error)
}

type Actor struct{ TenantID, UserID int64 }
type Project struct {
	ID            int64     `json:"id,string"`
	Name          string    `json:"name"`
	Description   string    `json:"description"`
	Icon          string    `json:"icon"` // Legacy display text only.
	HasIcon       bool      `json:"has_icon"`
	IconStorageID *int64    `json:"icon_storage_id,string,omitempty"` // omitted keeps the icon, zero removes it
	IconTicket    string    `json:"icon_ticket,omitempty"`
	CreatorID     int64     `json:"creator_id,string"`
	AppIDs        []string  `json:"appids"`
	MemberIDs     []string  `json:"member_ids,omitempty"`
	Version       int       `json:"version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && strings.TrimSpace(name) == name && utf8.RuneCountInString(name) <= 128 && !strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, unicode.IsControl) < 0
}

type reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Recheck live membership even for requests without a workspace session (MCP).
const actorSQL = ` FROM tenant_member m JOIN account a ON a.id=m.account_id AND a.status=1
 JOIN tenant t ON t.id=m.tenant_id AND t.status=1
 WHERE m.tenant_id=? AND m.account_id=?`
const allowedSQL = ` AND (m.role=1 OR EXISTS(SELECT 1 FROM tenant_role_permission r
 WHERE r.tenant_id=m.tenant_id AND r.role=m.role AND r.permission_key=?))`
const assignedSQL = ` AND (m.role=1 OR EXISTS(SELECT 1 FROM project_member pm WHERE pm.member_id=m.id AND pm.project_id=p.id))`

func check(ctx context.Context, q reader, a Actor, pid int64, key tenantperm.Key) error {
	query := "SELECT 1" + actorSQL + allowedSQL
	args := []any{a.TenantID, a.UserID, key}
	if pid != 0 {
		query += ` AND EXISTS(SELECT 1 FROM workspace_project p WHERE p.tenant_id=m.tenant_id AND p.id=?` + assignedSQL + ")"
		args = append(args, pid)
	}
	var one int
	err := q.QueryRowContext(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return tenant.ErrForbidden
	}
	return err
}

func stringsFor(ctx context.Context, q reader, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read only
	out := []string{}
	for rows.Next() {
		var v string
		if err = rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) List(ctx context.Context, a Actor) ([]Project, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT p.id,p.name,p.icon,p.icon_storage_id>0,p.description,p.creator_id,p.version,p.created_at,p.updated_at FROM workspace_project p
 WHERE p.tenant_id=? AND EXISTS(SELECT 1`+actorSQL+allowedSQL+assignedSQL+`) ORDER BY p.updated_at DESC`, a.TenantID, a.TenantID, a.UserID, tenantperm.ProjectRead)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read only
	out := []Project{}
	for rows.Next() {
		var p Project
		if err = rows.Scan(&p.ID, &p.Name, &p.Icon, &p.HasIcon, &p.Description, &p.CreatorID, &p.Version, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	assign := check(ctx, s.DB, a, 0, tenantperm.ProjectAssign)
	if assign != nil && !errors.Is(assign, tenant.ErrForbidden) {
		return nil, assign
	}
	for i := range out {
		p := &out[i]
		if assign == nil {
			p.MemberIDs, err = stringsFor(ctx, s.DB, `SELECT m.account_id FROM tenant_member m JOIN project_member pm ON pm.member_id=m.id WHERE m.tenant_id=? AND pm.project_id=?`, a.TenantID, p.ID)
			if err != nil {
				return nil, err
			}
		}
		p.AppIDs, err = stringsFor(ctx, s.DB, `SELECT x.appid FROM project_authorizer x JOIN authorizer au ON x.appid=au.appid AND au.tenant_id=?
 JOIN tenant_member m ON m.tenant_id=au.tenant_id AND m.account_id=? WHERE x.project_id=? AND
 (m.role<>3 OR EXISTS(SELECT 1 FROM member_authorizer ma WHERE ma.tenant_id=m.tenant_id AND ma.account_id=m.account_id AND ma.authorizer_appid=x.appid))`, a.TenantID, a.UserID, p.ID)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) Save(ctx context.Context, a Actor, p *Project) error {
	return s.save(ctx, a, p, false)
}
func (s *Store) Assign(ctx context.Context, a Actor, p *Project) error {
	if p.ID <= 0 || p.MemberIDs == nil {
		return ErrInput
	}
	return s.save(ctx, a, p, true)
}
func (s *Store) save(ctx context.Context, a Actor, p *Project, assignment bool) error {
	if !assignment && !validName(p.Name) || utf8.RuneCountInString(p.Description) > 4000 {
		return ErrInput
	}
	if !assignment && p.IconStorageID != nil && *p.IconStorageID != 0 {
		scope, err := s.UploadScope(ctx, a, p.ID, true, "")
		if err != nil {
			return err
		}
		service, err := s.Storage(ctx)
		if err != nil {
			return err
		}
		if !service.Bound(ctx, scope, p.IconTicket, *p.IconStorageID) {
			return ErrInput
		}
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // committed on success
	var role tenantperm.Role
	if err = tx.QueryRowContext(ctx, "SELECT m.role"+actorSQL+" FOR UPDATE", a.TenantID, a.UserID).Scan(&role); err != nil {
		return tenant.ErrForbidden
	}
	create := p.ID == 0
	if create {
		if err = check(ctx, tx, a, 0, tenantperm.ProjectCreate); err != nil {
			return err
		}
		if len(p.MemberIDs) > 0 {
			if err = check(ctx, tx, a, 0, tenantperm.ProjectAssign); err != nil {
				return err
			}
		}
		me := strconv.FormatInt(a.UserID, 10)
		if !slices.Contains(p.MemberIDs, me) {
			p.MemberIDs = append(p.MemberIDs, me)
		}
		err = s.IDs.Insert(ctx, "workspace_project", func(id int64) error {
			p.ID = id
			_, e := tx.ExecContext(ctx, `INSERT INTO workspace_project(id,tenant_id,name,description,creator_id,created_at,updated_at) VALUES(?,?,?,?,?,NOW(6),NOW(6))`, id, a.TenantID, p.Name, p.Description, a.UserID)
			return e
		})
	} else if assignment {
		if err = changed(tx.ExecContext(ctx, "UPDATE workspace_project SET version=version+1,updated_at=NOW(6) WHERE id=? AND tenant_id=? AND version=?", p.ID, a.TenantID, p.Version)); err != nil {
			return err
		}
	} else {
		if err = check(ctx, tx, a, p.ID, tenantperm.ProjectEdit); err != nil {
			return err
		}
		var result sql.Result
		result, err = tx.ExecContext(ctx, `UPDATE workspace_project SET name=?,description=?,version=version+1,updated_at=NOW(6) WHERE id=? AND tenant_id=? AND version=?`, p.Name, p.Description, p.ID, a.TenantID, p.Version)
		if err == nil {
			if n, _ := result.RowsAffected(); n == 0 {
				return ErrConflict
			}
		}
	}
	if database.IsDuplicateKey(err, "uk_project_name") {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if p.MemberIDs != nil {
		if !create {
			if err = check(ctx, tx, a, p.ID, tenantperm.ProjectAssign); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM project_member WHERE project_id=?", p.ID); err != nil {
			return err
		}
		for _, uid := range p.MemberIDs {
			userID, e := strconv.ParseInt(uid, 10, 64)
			if e != nil || userID <= 0 {
				return ErrInput
			}
			err = s.IDs.Insert(ctx, "project_member", func(id int64) error {
				res, e := tx.ExecContext(ctx, `INSERT INTO project_member(id,project_id,member_id) SELECT ?,?,id FROM tenant_member WHERE tenant_id=? AND account_id=?`, id, p.ID, a.TenantID, userID)
				if e != nil {
					return e
				}
				if n, _ := res.RowsAffected(); n == 0 {
					return ErrInput
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	if !assignment && p.AppIDs != nil {
		if role == tenantperm.RoleUser {
			return tenant.ErrForbidden
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM project_authorizer WHERE project_id=?", p.ID); err != nil {
			return err
		}
		for _, app := range p.AppIDs {
			err = s.IDs.Insert(ctx, "project_authorizer", func(id int64) error {
				res, e := tx.ExecContext(ctx, `INSERT INTO project_authorizer(id,project_id,appid) SELECT ?,?,appid FROM authorizer WHERE tenant_id=? AND appid=? AND auth_status=1 AND account_type IN(1,2)`, id, p.ID, a.TenantID, app)
				if e != nil {
					return e
				}
				if n, _ := res.RowsAffected(); n == 0 {
					return ErrInput
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	if !assignment && p.IconStorageID != nil {
		if _, err = tx.ExecContext(ctx, "UPDATE workspace_project SET icon='',icon_storage_id=? WHERE tenant_id=? AND id=?", *p.IconStorageID, a.TenantID, p.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
