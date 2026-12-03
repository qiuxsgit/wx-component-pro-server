package tenant

import (
	"context"
	"fmt"
)

// PlatformTenant 补充运营列表所需的 owner 手机号。
type PlatformTenant struct {
	Tenant
	OwnerPhone string
}

type ListFilter struct {
	Search        string
	Status        *Status
	Limit, Offset int
}

// List 在未注销租户中按名称或 owner 手机号搜索。LOCATE 按字面匹配输入。
func (r *Repository) List(ctx context.Context, f ListFilter) ([]PlatformTenant, int, error) {
	from := " FROM tenant t JOIN account a ON a.id = t.owner_account_id WHERE t.status <> ?"
	args := []any{StatusDeleted}
	if f.Status != nil {
		from += " AND t.status = ?"
		args = append(args, *f.Status)
	}
	if f.Search != "" {
		from += " AND (LOCATE(?, t.name) > 0 OR LOCATE(?, a.phone) > 0)"
		args = append(args, f.Search, f.Search)
	}
	var total int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*)"+from, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("tenant.List count: %w", err)
	}
	query := "SELECT " + tenantColumns + ", a.phone" + from + " ORDER BY t.created_at DESC, t.id LIMIT ? OFFSET ?"
	rows, err := r.db.QueryContext(ctx, query, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("tenant.List: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	var items []PlatformTenant
	for rows.Next() {
		var phone string
		tn, err := scanTenant(rows, &phone)
		if err != nil {
			return nil, 0, fmt.Errorf("tenant.List scan: %w", err)
		}
		items = append(items, PlatformTenant{Tenant: *tn, OwnerPhone: phone})
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("tenant.List rows: %w", err)
	}
	return items, total, nil
}
