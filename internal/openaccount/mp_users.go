package openaccount

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

type MPUser struct {
	OpenID        string    `json:"openid"`
	UnionID       string    `json:"unionid"`
	FirstSeenAt   time.Time `json:"first_seen_at"`
	LastSeenAt    time.Time `json:"last_seen_at"`
	ExchangeCount int64     `json:"exchange_count"`
}
type MPUsers struct {
	Total int64    `json:"total"`
	Items []MPUser `json:"items"`
}

// 共享锁固定本次读写的账号归属，允许同一小程序的不同用户并行登录。
func lockMP(ctx context.Context, tx *sql.Tx, sc Scope) (string, error) {
	id := sc.AppID
	current, b, allowed, err := scanBinding(tx.QueryRowContext(ctx, selectBinding+" AND a.account_type=2 FOR SHARE", id, id, id), id)
	if err != nil {
		return "", err
	}
	if current != sc {
		return "", ErrChanged
	}
	if !allowed || b.State != "bound" || b.failed || b.action != "" || b.OpenAppID == "" {
		return "0", nil
	}
	return b.BindingID, nil
}

func (r *Repository) RecordMPLogin(ctx context.Context, sc Scope, openid string) error {
	now := time.Now()
	err := r.recordMPLogin(ctx, sc, openid, now)
	// 并发首次插入时先释放重复键的共享锁，再重新核对归属并更新。
	if database.IsDuplicateKey(err, "uk_mp_login_user") {
		return r.recordMPLogin(ctx, sc, openid, now)
	}
	return err
}

func (r *Repository) recordMPLogin(ctx context.Context, sc Scope, openid string, now time.Time) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 已提交时事务已结束
	if _, err = lockMP(ctx, tx, sc); err != nil {
		return err
	}
	const where = " WHERE tenant_id=? AND appid=? AND ownership=? AND openid=?"
	var id int64
	err = tx.QueryRowContext(ctx, "SELECT id FROM mp_login_user"+where, sc.TenantID, sc.AppID, sc.Ownership, openid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.ids.Insert(ctx, "mp_login_user", func(pk int64) error {
			_, e := tx.ExecContext(ctx, `INSERT INTO mp_login_user (id,tenant_id,appid,ownership,openid,first_seen_at,last_seen_at) VALUES(?,?,?,?,?,?,?)`, pk, sc.TenantID, sc.AppID, sc.Ownership, openid, now, now)
			return e
		})
	} else if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE mp_login_user SET exchange_count=exchange_count+1,
 first_seen_at=LEAST(first_seen_at,?),last_seen_at=GREATEST(last_seen_at,?) WHERE id=?`, now, now, id)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *Repository) ListMPUsers(ctx context.Context, sc Scope, openid string, page, size int) (MPUsers, error) {
	result := MPUsers{Items: []MPUser{}}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return result, err
	}
	defer tx.Rollback() //nolint:errcheck // 已提交时事务已结束
	version, err := lockMP(ctx, tx, sc)
	if err != nil {
		return result, err
	}
	where := " WHERE u.tenant_id=? AND u.appid=? AND u.ownership=?"
	args := []any{sc.TenantID, sc.AppID, sc.Ownership}
	if openid != "" {
		where += " AND u.openid=?"
		args = append(args, openid)
	}
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM mp_login_user u"+where, args...).Scan(&result.Total); err != nil {
		return result, err
	}
	args = append([]any{version}, args...)
	rows, err := tx.QueryContext(ctx, `SELECT u.openid,COALESCE(i.unionid,''),u.first_seen_at,u.last_seen_at,u.exchange_count
 FROM mp_login_user u LEFT JOIN mp_union_identity i ON i.binding_id=CAST(? AS SIGNED) AND i.openid=u.openid
 AND i.tenant_id=u.tenant_id AND i.appid=u.appid AND i.ownership=u.ownership AND i.conflict=0`+where+
		" ORDER BY u.last_seen_at DESC,u.openid LIMIT ? OFFSET ?", append(args, size, (page-1)*size)...)
	if err != nil {
		return result, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err below
	for rows.Next() {
		var u MPUser
		if err = rows.Scan(&u.OpenID, &u.UnionID, &u.FirstSeenAt, &u.LastSeenAt, &u.ExchangeCount); err != nil {
			return result, err
		}
		result.Items = append(result.Items, u)
	}
	if err = rows.Err(); err != nil {
		return result, err
	}
	return result, tx.Commit()
}
