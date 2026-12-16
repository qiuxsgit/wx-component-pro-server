package officialmenu

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	"github.com/go-sql-driver/mysql"
)

type storage interface {
	read(context.Context, Scope) (State, error)
	update(context.Context, Scope, func(*State) error) (State, error)
}

type repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// Avoid racing on a missing row's gap lock. Only the workspace unique key
// means a concurrent initializer won. A primary key collision is an error.
func (r repository) ensure(ctx context.Context, q Scope) error {
	var id int64
	err := r.db.QueryRowContext(ctx, "SELECT id FROM official_menu_workspace WHERE tenant_id=? AND appid=?", q.TenantID, q.AppID).Scan(&id)
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	err = r.ids.Insert(ctx, "official_menu_workspace", func(id int64) error {
		_, err := r.db.ExecContext(ctx, "INSERT INTO official_menu_workspace(id,tenant_id,appid,drafts) VALUES(?,?,?,JSON_ARRAY())", id, q.TenantID, q.AppID)
		return err
	})
	var dup *mysql.MySQLError
	if errors.As(err, &dup) && dup.Number == 1062 && (strings.HasSuffix(dup.Message, ".uk_menu_workspace'") || strings.HasSuffix(dup.Message, "'uk_menu_workspace'")) {
		return nil
	}
	return err
}

func (r repository) read(ctx context.Context, q Scope) (State, error) { return r.update(ctx, q, nil) }

func (r repository) update(ctx context.Context, q Scope, f func(*State) error) (State, error) {
	if f != nil {
		if err := r.ensure(ctx, q); err != nil {
			return State{}, err
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return State{}, err
	}
	defer func() { _ = tx.Rollback() }()
	st, err := load(ctx, tx, q, f != nil)
	if err != nil || f == nil {
		return st, err
	}
	var prior int64
	if st.Pending != nil {
		prior = st.Pending.ID
	}
	if err = f(&st); err != nil {
		return State{}, err
	}
	data, err := json.Marshal(st.Drafts)
	if err != nil {
		return State{}, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE official_menu_workspace SET drafts=? WHERE tenant_id=? AND appid=?", data, q.TenantID, q.AppID); err != nil {
		return State{}, err
	}
	if err = writePending(ctx, tx, q, prior, st.Pending); err != nil {
		return State{}, err
	}
	return st, tx.Commit()
}

func load(ctx context.Context, tx *sql.Tx, q Scope, lock bool) (State, error) {
	var st State
	suffix := ""
	if lock {
		suffix = " FOR UPDATE"
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, "SELECT drafts FROM official_menu_workspace WHERE tenant_id=? AND appid=?"+suffix, q.TenantID, q.AppID).Scan(&raw)
	if !lock && errors.Is(err, sql.ErrNoRows) {
		st.Drafts = []Draft{}
	} else if err != nil {
		return st, err
	} else if err := json.Unmarshal(raw, &st.Drafts); err != nil {
		return st, err
	}
	var id, owner int64
	err = tx.QueryRowContext(ctx, "SELECT id,tenant_id,IF(tenant_id=?,operation,NULL) FROM official_menu_pending WHERE appid=?"+suffix, q.TenantID, q.AppID).Scan(&id, &owner, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if owner != q.TenantID {
		st.Pending = &Pending{ID: id, Transferred: true}
		return st, nil
	}
	err = json.Unmarshal(raw, &st.Pending)
	return st, err
}

func writePending(ctx context.Context, tx *sql.Tx, q Scope, prior int64, p *Pending) error {
	if p == nil {
		if prior == 0 {
			return nil
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM official_menu_pending WHERE appid=? AND id=?", q.AppID, prior)
		return err
	}
	if p.Transferred {
		return nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if prior == 0 {
		_, err = tx.ExecContext(ctx, "INSERT INTO official_menu_pending(id,tenant_id,appid,operation) VALUES(?,?,?,?)", p.ID, q.TenantID, q.AppID, raw)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE official_menu_pending SET operation=? WHERE id=? AND tenant_id=?", raw, prior, q.TenantID)
	}
	return err
}
