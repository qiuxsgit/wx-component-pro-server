package authorizer

import (
	"context"
	"database/sql"
	"errors"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

var ErrRegistrationScope = errors.New("注册的工作空间、成员权限或来源授权已变化")

type RegistrationScope struct {
	TenantID       int64
	AccountID      int64
	SessionVersion int64
	SourceAppID    string
}

// LockRegistrationScope keeps the authorization decision valid until the caller commits.
func LockRegistrationScope(ctx context.Context, tx *sql.Tx, scope RegistrationScope) error {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT t.id FROM tenant t
		JOIN tenant_member m ON m.tenant_id=t.id AND m.account_id=?
		JOIN account u ON u.id=m.account_id AND u.status=1 AND u.session_version=?
		JOIN authorizer source ON source.tenant_id=t.id AND source.appid=? AND source.auth_status=1
		LEFT JOIN tenant_role_permission p ON p.tenant_id=t.id AND p.role=m.role AND p.permission_key=?
		WHERE t.id=? AND t.status=1 AND (m.role=? OR (m.role=? AND p.id IS NOT NULL))
		FOR UPDATE`, scope.AccountID, scope.SessionVersion, scope.SourceAppID, tenantperm.AuthorizerAuthorize,
		scope.TenantID, tenantperm.RoleOwner, tenantperm.RoleAdmin).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRegistrationScope
	}
	return err
}

// ClaimRegisteredMiniProgram binds the newly authorized app while the registration scope is locked.
func (r *Repository) ClaimRegisteredMiniProgram(ctx context.Context, appID string, scope RegistrationScope) (OwnershipChange, error) {
	return r.changeOwnership(ctx, appID, &scope.TenantID, claim, &scope)
}
