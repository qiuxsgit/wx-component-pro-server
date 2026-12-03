package mpdev

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

const (
	TemplateCommon  = 1
	TemplatePrivate = 2
)

var ErrInvalidVisibility = errors.New("模板可见性须为 1 或 2")
var ErrInvalidTemplateTenant = errors.New("分配的租户不存在或已注销")

type TemplatePolicy struct {
	Visibility int
	TenantIDs  []int64
}

func (p TemplatePolicy) VisibleTo(tid int64) bool {
	return p.Visibility == TemplateCommon || (p.Visibility == TemplatePrivate && slices.Contains(p.TenantIDs, tid))
}

type VisibilityRepository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewVisibilityRepository(db *sql.DB, ids *idgen.Generator) *VisibilityRepository {
	return &VisibilityRepository{db: db, ids: ids}
}

// Policies includes the private, unassigned default for every requested template.
func (r *VisibilityRepository) Policies(ctx context.Context, ids []int64) (map[int64]TemplatePolicy, error) {
	policies := make(map[int64]TemplatePolicy, len(ids))
	if len(ids) == 0 {
		return policies, nil
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		policies[id] = TemplatePolicy{Visibility: TemplatePrivate, TenantIDs: []int64{}}
		args = append(args, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	q := `SELECT v.template_id,v.visibility,t.tenant_id
 FROM template_visibility v LEFT JOIN template_tenant t ON t.template_id=v.template_id
 WHERE v.template_id IN (` + placeholders + ") ORDER BY t.tenant_id"
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var id int64
		var visibility int
		var tenant sql.NullInt64
		if err := rows.Scan(&id, &visibility, &tenant); err != nil {
			return nil, err
		}
		p := policies[id]
		p.Visibility = visibility
		if tenant.Valid {
			p.TenantIDs = append(p.TenantIDs, tenant.Int64)
		}
		policies[id] = p
	}
	return policies, rows.Err()
}

func (r *VisibilityRepository) Save(ctx context.Context, id int64, visibility int, tenantIDs []int64) error {
	switch visibility {
	case TemplateCommon:
		tenantIDs = nil
	case TemplatePrivate:
		tenantIDs = slices.Clone(tenantIDs)
		slices.Sort(tenantIDs)
		tenantIDs = slices.Compact(tenantIDs)
	default:
		return ErrInvalidVisibility
	}
	assignmentIDs := make([]int64, len(tenantIDs))
	for i := range assignmentIDs {
		pk, err := r.ids.Next(ctx, "template_tenant")
		if err != nil {
			return err
		}
		assignmentIDs[i] = pk
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	// Tenant deletion locks the tenant before removing its assignments.
	for _, tid := range tenantIDs {
		var status tenant.Status
		err := tx.QueryRowContext(ctx, "SELECT status FROM tenant WHERE id=? FOR SHARE", tid).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) || status == tenant.StatusDeleted {
			return ErrInvalidTemplateTenant
		}
		if err != nil {
			return err
		}
	}
	now := time.Now()
	if err := r.savePolicy(ctx, tx, id, visibility, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM template_tenant WHERE template_id=?", id); err != nil {
		return err
	}
	for i, tid := range tenantIDs {
		_, err := tx.ExecContext(ctx, `INSERT INTO template_tenant(id,template_id,tenant_id,created_at,updated_at)
 VALUES (?,?,?,?,?)`, assignmentIDs[i], id, tid, now, now)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *VisibilityRepository) savePolicy(ctx context.Context, tx *sql.Tx, id int64, visibility int, now time.Time) error {
	var pk int64
	err := tx.QueryRowContext(ctx, "SELECT id FROM template_visibility WHERE template_id=? FOR UPDATE", id).Scan(&pk)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.ids.Insert(ctx, "template_visibility", func(pk int64) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO template_visibility(id,template_id,visibility,created_at,updated_at) VALUES (?,?,?,?,?)`, pk, id, visibility, now, now)
			return err
		})
		if !database.IsDuplicateKey(err, "uk_template_visibility") {
			return err
		}
	} else if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE template_visibility SET visibility=?,updated_at=? WHERE template_id=?", visibility, now, id)
	return err
}

func (r *VisibilityRepository) Delete(ctx context.Context, id int64) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	if _, err := tx.ExecContext(ctx, "DELETE FROM template_visibility WHERE template_id=?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM template_tenant WHERE template_id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}
