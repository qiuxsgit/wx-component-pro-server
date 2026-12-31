package authorizer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// OABinding returns the active ownership generation for the requested tenant.
func (r *Repository) OABinding(ctx context.Context, tenantID int64, appID string) (string, error) {
	var bound time.Time
	err := r.db.QueryRowContext(ctx, `SELECT a.tenant_bound_at FROM authorizer a
		JOIN tenant t ON t.id=a.tenant_id AND t.status=1
		WHERE a.appid=? AND CAST(a.appid AS BINARY)=? AND a.tenant_id=? AND a.account_type=1 AND a.auth_status=1
		AND a.tenant_bound_at IS NOT NULL AND (a.unauthorized_at IS NULL OR a.tenant_bound_at >= a.unauthorized_at)`, appID, appID, tenantID).Scan(&bound)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("authorizer.OABinding: %w", err)
	}
	return strconv.FormatInt(bound.UnixMicro(), 10), nil
}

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
	ServiceType int8   `json:"service_type"`
	Binding     string `json:"-"`
}

// ListProfilesForTenant limits users to their assignments within the owning tenant.
func (r *Repository) ListProfilesForTenant(ctx context.Context, tenantID int64, accountID *int64) ([]TenantSummary, error) {
	return r.listProfilesForTenant(ctx, tenantID, accountID, false)
}

// ListOAProfiles returns only active official accounts with a current binding.
func (r *Repository) ListOAProfiles(ctx context.Context, tenantID int64, accountID *int64) ([]TenantSummary, error) {
	return r.listProfilesForTenant(ctx, tenantID, accountID, true)
}

func (r *Repository) listProfilesForTenant(ctx context.Context, tenantID int64, accountID *int64, oaOnly bool) ([]TenantSummary, error) {
	query := `SELECT a.appid, a.account_type, a.nick_name, a.head_img, a.auth_status, a.service_type, a.tenant_bound_at
        FROM authorizer a WHERE a.tenant_id = ?`
	args := []any{tenantID}
	if oaOnly {
		query += ` AND a.account_type=1 AND a.auth_status=1 AND a.tenant_bound_at IS NOT NULL
		AND (a.unauthorized_at IS NULL OR a.tenant_bound_at >= a.unauthorized_at)`
	}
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
		var bound sql.NullTime
		if err := rows.Scan(&p.AppID, &p.AccountType, &p.NickName, &p.HeadImg, &p.AuthStatus, &p.ServiceType, &bound); err != nil {
			return nil, fmt.Errorf("authorizer.ListProfilesForTenant scan: %w", err)
		}
		if oaOnly && bound.Valid {
			p.Binding = strconv.FormatInt(bound.Time.UnixMicro(), 10)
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

type SyncAccount struct {
	TenantID int64  `json:"tenant_id,string"`
	AppID    string `json:"appid"`
	Binding  string `json:"binding"`
}

// SyncAccounts returns active bindings for the OA scheduler; it grants no member permissions.
func (r *Repository) SyncAccounts(ctx context.Context, after string) ([]SyncAccount, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT a.tenant_id,a.appid,a.tenant_bound_at FROM authorizer a
 JOIN tenant t ON t.id=a.tenant_id AND t.status=1
 WHERE a.appid>? AND a.account_type=1 AND a.auth_status=1 AND a.tenant_bound_at IS NOT NULL
 AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at)
 ORDER BY a.appid LIMIT 100`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Rows.Err reports iteration errors.
	accounts := []SyncAccount{}
	for rows.Next() {
		var a SyncAccount
		var bound time.Time
		if err := rows.Scan(&a.TenantID, &a.AppID, &bound); err != nil {
			return nil, err
		}
		a.Binding = strconv.FormatInt(bound.UnixMicro(), 10)
		accounts = append(accounts, a)
	}
	return accounts, rows.Err()
}
