package authorizer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// TenantOf distinguishes an unbound authorizer (nil) from an unknown appid.
func (r *Repository) TenantOf(ctx context.Context, appID string) (*int64, error) {
	var id *int64
	err := r.db.QueryRowContext(ctx, "SELECT tenant_id FROM authorizer WHERE appid = ?", appID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("authorizer.TenantOf: %w", err)
	}
	return id, nil
}

// Summary contains the public fields shared by the tenant and platform lists.
type Summary struct {
	AppID       string `json:"appid"`
	AccountType int8   `json:"account_type"`
	NickName    string `json:"nick_name"`
	HeadImg     string `json:"head_img"`
	AuthStatus  int8   `json:"auth_status"`
}

// TenantSummary adds the WeChat service type used by the tenant console.
type TenantSummary struct {
	Summary
	ServiceType int8 `json:"service_type"`
}

// ListProfilesForTenant limits users to their assignments within the owning tenant.
func (r *Repository) ListProfilesForTenant(ctx context.Context, tenantID int64, accountID *int64) ([]TenantSummary, error) {
	query := `SELECT a.appid, a.account_type, a.nick_name, a.head_img, a.auth_status, a.service_type
        FROM authorizer a WHERE a.tenant_id = ?`
	args := []any{tenantID}
	if accountID != nil {
		query += ` AND EXISTS (SELECT 1 FROM member_authorizer m
            WHERE m.tenant_id = a.tenant_id AND m.authorizer_appid = a.appid AND m.account_id = ?)`
		args = append(args, *accountID)
	}
	rows, err := r.db.QueryContext(ctx, query+" ORDER BY a.created_at, a.appid", args...)
	if err != nil {
		return nil, fmt.Errorf("authorizer.ListProfilesForTenant: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	out := []TenantSummary{}
	for rows.Next() {
		var p TenantSummary
		if err := rows.Scan(&p.AppID, &p.AccountType, &p.NickName, &p.HeadImg, &p.AuthStatus, &p.ServiceType); err != nil {
			return nil, fmt.Errorf("authorizer.ListProfilesForTenant scan: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("authorizer.ListProfilesForTenant rows: %w", err)
	}
	return out, nil
}

// PlatformSummary contains only the fields the platform list exposes.
type PlatformSummary struct {
	Summary
	TenantID   *int64 `json:"tenant_id,string"`
	TenantName string `json:"tenant_name"`
}

// ListPlatformSummaries keeps the existing creation order and reads ownership together with the profile.
func (r *Repository) ListPlatformSummaries(ctx context.Context, tenantID *int64, unbound bool) ([]PlatformSummary, error) {
	query := `SELECT a.appid,a.account_type,a.nick_name,a.head_img,a.auth_status,a.tenant_id,COALESCE(t.name,'')
 FROM authorizer a LEFT JOIN tenant t ON t.id=a.tenant_id`
	var args []any
	switch {
	case unbound:
		query += " WHERE a.tenant_id IS NULL"
	case tenantID != nil:
		query += " WHERE a.tenant_id=?"
		args = append(args, *tenantID)
	}
	rows, err := r.db.QueryContext(ctx, query+" ORDER BY a.created_at,a.appid", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	out := []PlatformSummary{}
	for rows.Next() {
		var p PlatformSummary
		if err := rows.Scan(&p.AppID, &p.AccountType, &p.NickName, &p.HeadImg, &p.AuthStatus, &p.TenantID, &p.TenantName); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
