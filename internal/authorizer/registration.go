package authorizer

import (
	"context"
	"database/sql"
	"errors"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

var ErrRegistrationScope = errors.New("注册的工作空间、成员权限或来源授权已变化")

type RegistrationScope struct {
	AttemptID            int64
	Platform             bool
	RequireAuthorization bool
	TenantID             int64
	AccountID            int64
	SessionVersion       int64
	SourceAppID          string
}

// LockRegistrationScope keeps the authorization decision valid until the caller commits.
func LockRegistrationScope(ctx context.Context, tx *sql.Tx, scope RegistrationScope) error {
	var id int64
	var err error
	if scope.Platform {
		err = tx.QueryRowContext(ctx, `SELECT t.id FROM tenant t JOIN admin_user u ON u.id=? AND u.status=1 AND u.session_version=?
		WHERE t.id=? AND t.status=1 FOR UPDATE`, scope.AccountID, scope.SessionVersion, scope.TenantID).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT t.id FROM tenant t
		JOIN tenant_member m ON m.tenant_id=t.id AND m.account_id=?
		JOIN account u ON u.id=m.account_id AND u.status=1 AND u.session_version=?
		LEFT JOIN tenant_role_permission p ON p.tenant_id=t.id AND p.role=m.role AND p.permission_key=?
		LEFT JOIN tenant_role_permission auth ON auth.tenant_id=t.id AND auth.role=m.role AND auth.permission_key=?
		WHERE t.id=? AND t.status=1 AND (m.role=? OR (m.role=? AND p.id IS NOT NULL AND (?=0 OR auth.id IS NOT NULL)))
		FOR UPDATE`, scope.AccountID, scope.SessionVersion, tenantperm.MPRegistrationManage, tenantperm.AuthorizerAuthorize,
			scope.TenantID, tenantperm.RoleOwner, tenantperm.RoleAdmin, scope.RequireAuthorization).Scan(&id)
	}
	if err == nil && scope.SourceAppID != "" {
		err = tx.QueryRowContext(ctx, `SELECT id FROM authorizer WHERE tenant_id=? AND appid=? AND auth_status=1 AND account_type=1
		AND JSON_EXTRACT(raw_info,'$.verify_type_info.id')=CAST('0' AS JSON) AND JSON_CONTAINS(func_ids,'27') FOR UPDATE`, scope.TenantID, scope.SourceAppID).Scan(&id)
	}
	if err == nil && scope.AttemptID != 0 {
		err = tx.QueryRowContext(ctx, `SELECT id FROM mp_registration_attempt WHERE id=? AND tenant_id=?
		AND status IN ('partial','processing') AND recovery='contact_platform' AND resolution IS NULL FOR UPDATE`, scope.AttemptID, scope.TenantID).Scan(&id)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRegistrationScope
	}
	return err
}

// ClaimRegisteredMiniProgram binds the newly authorized app while the registration scope is locked.
func (r *Repository) ClaimRegisteredMiniProgram(ctx context.Context, appID string, scope RegistrationScope) (OwnershipChange, error) {
	return r.changeOwnership(ctx, appID, &scope.TenantID, claim, &scope)
}
