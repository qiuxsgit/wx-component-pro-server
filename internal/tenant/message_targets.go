package tenant

import (
	"context"
	"strconv"
	"time"
)

type MessageTarget struct {
	AppID     string `json:"appid"`
	Name      string `json:"name"`
	Ownership string `json:"ownership"`
}

const (
	memberTargets = ` AND EXISTS(SELECT 1 FROM tenant_member m
 JOIN account u ON u.id=m.account_id AND u.status=1
 WHERE m.tenant_id=a.tenant_id AND m.account_id=? AND (m.role IN (1,2) OR
 (m.role=3 AND EXISTS(SELECT 1 FROM member_authorizer ma
 WHERE ma.tenant_id=m.tenant_id AND ma.account_id=m.account_id
 AND CAST(ma.authorizer_appid AS BINARY)=CAST(a.appid AS BINARY)))))`
	platformTargets = ` AND EXISTS(SELECT 1 FROM admin_user u WHERE u.id=? AND u.status=1 AND u.role IN ('owner','admin'))`
	// 小程序自身发送和跳转共用归属快照。具体动作由调用方分别校验。
	keyTargets = ` AND EXISTS(SELECT 1 FROM tenant_access_key k` + keyScopeJoins + `
 WHERE k.tenant_id=a.tenant_id AND k.id=? AND k.revoked_at IS NULL
 AND (k.expires_at IS NULL OR k.expires_at>?)
 AND (s.id IS NOT NULL OR p.id IS NOT NULL))`
)

func (r *Repository) ListMessageTargets(ctx context.Context, tid, userID int64) ([]MessageTarget, error) {
	return r.messageTargets(ctx, tid, userID, memberTargets, "")
}

func (r *Repository) ListPlatformMessageTargets(ctx context.Context, tid, adminID int64) ([]MessageTarget, error) {
	return r.messageTargets(ctx, tid, adminID, platformTargets, "")
}

func (r *Repository) MemberMessageTarget(ctx context.Context, tid, userID int64, app string) (MessageTarget, error) {
	return r.messageTarget(ctx, tid, userID, memberTargets, app)
}

func (r *Repository) PlatformMessageTarget(ctx context.Context, tid, adminID int64, app string) (MessageTarget, error) {
	return r.messageTarget(ctx, tid, adminID, platformTargets, app)
}

func (r *Repository) KeyMessageTarget(ctx context.Context, tid, keyID int64, app string) (MessageTarget, error) {
	return r.messageTarget(ctx, tid, keyID, keyTargets, app)
}

func (r *Repository) CheckMessageTarget(ctx context.Context, tid, userID int64, app, ownership string) error {
	return r.checkMessageTarget(ctx, tid, userID, memberTargets, app, ownership)
}

func (r *Repository) CheckPlatformMessageTarget(ctx context.Context, tid, adminID int64, app, ownership string) error {
	return r.checkMessageTarget(ctx, tid, adminID, platformTargets, app, ownership)
}

func (r *Repository) CheckKeyMessageTarget(ctx context.Context, tid, keyID int64, app, ownership string) error {
	return r.checkMessageTarget(ctx, tid, keyID, keyTargets, app, ownership)
}

func (r *Repository) checkMessageTarget(ctx context.Context, tid, actorID int64, scope, app, ownership string) error {
	target, err := r.messageTarget(ctx, tid, actorID, scope, app)
	if err == nil && target.Ownership != ownership {
		return ErrForbidden
	}
	return err
}

func (r *Repository) messageTarget(ctx context.Context, tid, actorID int64, scope, app string) (MessageTarget, error) {
	if app == "" {
		return MessageTarget{}, ErrForbidden
	}
	targets, err := r.messageTargets(ctx, tid, actorID, scope, app)
	if err != nil {
		return MessageTarget{}, err
	}
	if len(targets) == 0 {
		return MessageTarget{}, ErrForbidden
	}
	return targets[0], nil
}

func (r *Repository) messageTargets(ctx context.Context, tid, actorID int64, scope, app string) ([]MessageTarget, error) {
	if actorID <= 0 {
		return nil, ErrForbidden
	}
	query := `SELECT a.appid,a.nick_name,a.tenant_bound_at FROM authorizer a
 JOIN tenant t ON t.id=a.tenant_id AND t.status=1
 WHERE a.tenant_id=? AND a.account_type=2 AND a.auth_status=1 AND a.tenant_bound_at IS NOT NULL
 AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at)` + scope
	args := []any{tid, actorID}
	if scope == keyTargets {
		args = append(args, time.Now())
	}
	if app != "" {
		query += ` AND a.appid=? AND CAST(a.appid AS BINARY)=?`
		args = append(args, app, app)
	}
	rows, err := r.db.QueryContext(ctx, query+" ORDER BY a.appid", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	targets := []MessageTarget{}
	for rows.Next() {
		var target MessageTarget
		var bound time.Time
		if err := rows.Scan(&target.AppID, &target.Name, &bound); err != nil {
			return nil, err
		}
		target.Ownership = strconv.FormatInt(bound.UnixMicro(), 10)
		targets = append(targets, target)
	}
	return targets, rows.Err()
}

func (r *Repository) CheckMessageAdmin(ctx context.Context, id int64) error {
	var active bool
	err := r.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM admin_user u WHERE u.id=? AND u.status=1 AND u.role IN ('owner','admin'))", id).Scan(&active)
	if err == nil && !active {
		return ErrForbidden
	}
	return err
}
