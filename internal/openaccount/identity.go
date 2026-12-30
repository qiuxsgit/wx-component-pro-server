package openaccount

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

var ErrConflict = errors.New("微信身份信息冲突，请核实")

func (s *Service) Capture(ctx context.Context, appID string) (Scope, Snapshot, error) {
	sc, b, _, err := s.repo.load(ctx, appID)
	return sc, b.Snapshot, err
}

func (s *Service) SaveMP(ctx context.Context, sc Scope, snap Snapshot, openID, unionID string) error {
	if strings.TrimSpace(openID) == "" || strings.TrimSpace(unionID) == "" {
		return nil
	}
	_, err := s.repo.mpIdentity(ctx, sc, snap, openID, unionID)
	return err
}

func (s *Service) LookupMP(ctx context.Context, sc Scope, snap Snapshot, openID string) (string, error) {
	return s.repo.mpIdentity(ctx, sc, snap, openID, "")
}

type identityStore interface {
	RecordMPLogin(context.Context, Scope, string) error
	mpIdentity(context.Context, Scope, Snapshot, string, string) (string, error)
}

// 与关系变更共用行锁。没有新值时只查询，未命中返回空串。
func (r *Repository) mpIdentity(ctx context.Context, sc Scope, snap Snapshot, openID, incoming string) (string, error) {
	if snap.State != "bound" || snap.BindingID == "" || snap.OpenAppID == "" {
		return "", ErrChanged
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return "", err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后已结束
	id := sc.AppID
	current, b, allowed, err := scanBinding(tx.QueryRowContext(ctx, selectBinding+" AND a.account_type=2 FOR UPDATE", id, id, id), id)
	if err != nil {
		return "", err
	}
	if current != sc || b.Snapshot != snap {
		return "", ErrChanged
	}
	if incoming == "" {
		if !allowed {
			return "", ErrPermission
		}
		if b.failed {
			return "", ErrUpstream
		}
	}
	var stored string
	var conflict bool
	err = tx.QueryRowContext(ctx, `SELECT unionid,conflict FROM mp_union_identity WHERE binding_id=CAST(? AS SIGNED) AND openid=?`, snap.BindingID, openID).Scan(&stored, &conflict)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if incoming == "" {
			return "", nil
		}
		err = r.ids.Insert(ctx, "mp_union_identity", func(pk int64) error {
			_, e := tx.ExecContext(ctx, `INSERT INTO mp_union_identity
 (id,tenant_id,appid,ownership,binding_id,open_appid,openid,unionid) VALUES(?,?,?,?,?,?,?,?)`, pk, sc.TenantID, id, sc.Ownership, snap.BindingID, snap.OpenAppID, openID, incoming)
			return e
		})
		if err != nil {
			return "", err
		}
		return "", tx.Commit()
	case err != nil:
		return "", err
	case conflict:
		return "", ErrConflict
	case incoming == "" || incoming == stored:
		return stored, nil
	}
	// 保留首个值，冲突标记提交后才返回业务错误。
	if _, err = tx.ExecContext(ctx, `UPDATE mp_union_identity SET conflict=1 WHERE binding_id=CAST(? AS SIGNED) AND openid=?`, snap.BindingID, openID); err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return "", ErrConflict
}

// VerifyUnionID 在下游查询返回前复核关系、权限及最近一次核实结果。
func (s *Service) VerifyUnionID(ctx context.Context, sc Scope, snap Snapshot) error {
	current, b, allowed, err := s.repo.load(ctx, sc.AppID)
	if err != nil {
		return err
	}
	if current != sc || b.Snapshot != snap {
		return ErrChanged
	}
	if !allowed {
		return ErrPermission
	}
	if b.failed {
		return ErrUpstream
	}
	return nil
}
