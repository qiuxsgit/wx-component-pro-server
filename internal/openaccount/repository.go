package openaccount

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository { return &Repository{db, ids} }

const selectBinding = `SELECT a.tenant_id,a.tenant_bound_at,
 COALESCE(JSON_CONTAINS(a.func_ids, IF(a.account_type=1,'24','25')),0),
 COALESCE(b.tenant_id,0),COALESCE(b.ownership,''),COALESCE(b.binding_id,0),
 COALESCE(b.state,'unmanaged'),COALESCE(b.open_appid,''),COALESCE(b.check_failed,0),
 COALESCE(b.pending_action,''),COALESCE(b.previous_open_appid,''),COALESCE(b.pending_name,'')
 FROM authorizer a JOIN tenant t ON t.id=a.tenant_id AND t.status=1
 LEFT JOIN open_account_binding b ON b.appid=? AND b.active=1
 WHERE a.appid=? AND CAST(a.appid AS BINARY)=? AND a.account_type IN (1,2)
 AND a.auth_status=1 AND a.tenant_bound_at IS NOT NULL
 AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at)`

func (r *Repository) load(ctx context.Context, id string) (Scope, binding, bool, error) {
	return scanBinding(r.db.QueryRowContext(ctx, selectBinding, id, id, id), id)
}

// 从未核实成功的账号没有旧关系，重授后仍可沿用原网页授权流程。
func stateAfterTransfer(state string) string {
	if state == "unmanaged" {
		return "unmanaged"
	}
	return "pending"
}

func scanBinding(row *sql.Row, id string) (Scope, binding, bool, error) {
	sc := Scope{AppID: id}
	var bound time.Time
	var allowed bool
	var tenant, version int64
	var ownership string
	var b binding
	err := row.Scan(&sc.TenantID, &bound, &allowed, &tenant, &ownership, &version, &b.State, &b.OpenAppID, &b.failed, &b.action, &b.previous, &b.name)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrChanged
	}
	if err != nil {
		return Scope{}, binding{}, false, err
	}
	sc.Ownership = strconv.FormatInt(bound.UnixMicro(), 10)
	if version != 0 {
		if tenant != sc.TenantID || ownership != sc.Ownership {
			// 迁移或重授后需重新核实，不暴露旧空间信息或退回旧身份逻辑。
			b = binding{Snapshot: Snapshot{State: stateAfterTransfer(b.State)}}
		} else if b.State != "unmanaged" {
			b.BindingID = strconv.FormatInt(version, 10)
		}
	}
	return sc, b, allowed, nil
}

// 锁住归属与当前版本再比较，微信请求始终在事务外。
func (r *Repository) save(ctx context.Context, sc Scope, old, next binding, group groupInfo) (binding, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return binding{}, err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后已结束
	id := sc.AppID
	current, b, allowed, err := scanBinding(tx.QueryRowContext(ctx, selectBinding+" FOR UPDATE", id, id, id), id)
	if err != nil {
		return binding{}, err
	}
	if current != sc || old != b {
		return binding{}, ErrChanged
	}
	if old.failed && next == old {
		return old, tx.Commit()
	}
	if !allowed && !next.failed {
		return binding{}, ErrPermission
	}
	// 绑定回查前只保留本空间已有目标，手填的新 AppID 须经微信核实后才能入库。
	if next.action == "bind" && !next.failed {
		err = tx.QueryRowContext(ctx, `SELECT open_appid FROM open_account WHERE tenant_id=? AND open_appid=? FOR UPDATE`, sc.TenantID, next.OpenAppID).Scan(&next.OpenAppID)
		if errors.Is(err, sql.ErrNoRows) {
			next.OpenAppID = ""
		} else if err != nil {
			return binding{}, err
		}
	}
	if next.State == "bound" && !next.failed {
		if err := r.touchGroup(ctx, tx, sc.TenantID, next.OpenAppID, group); err != nil {
			return binding{}, err
		}
	}
	if next.BindingID == "" {
		if _, err = tx.ExecContext(ctx, `UPDATE open_account_binding SET active=NULL WHERE appid=? AND active=1`, id); err != nil {
			return binding{}, err
		}
		err = r.ids.Insert(ctx, "open_account_binding", func(version int64) error {
			if next.State != "unmanaged" {
				next.BindingID = strconv.FormatInt(version, 10)
			}
			_, e := tx.ExecContext(ctx, `INSERT INTO open_account_binding
 (binding_id,appid,tenant_id,ownership,state,open_appid,checked_at,check_failed)
 VALUES(?,?,?,?,?,?,IF(?,NULL,NOW(6)),?)`, version, id, sc.TenantID, sc.Ownership, next.State, next.OpenAppID, next.failed, next.failed)
			return e
		})
	} else {
		_, err = tx.ExecContext(ctx, `UPDATE open_account_binding SET state=?,open_appid=?,check_failed=?,
 pending_action=?,previous_open_appid=?,pending_name=?,checked_at=IF(?,checked_at,NOW(6))
 WHERE binding_id=CAST(? AS SIGNED) AND active=1`, next.State, next.OpenAppID, next.failed, next.action, next.previous, next.name, next.failed || next.State == "pending", next.BindingID)
	}
	if err != nil {
		return binding{}, err
	}
	return next, tx.Commit()
}

func (r *Repository) touchGroup(ctx context.Context, tx *sql.Tx, tenant int64, target string, g groupInfo) error {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM open_account WHERE tenant_id=? AND open_appid=? FOR UPDATE`, tenant, target).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = r.ids.Insert(ctx, "open_account", func(id int64) error {
			_, e := tx.ExecContext(ctx, `INSERT INTO open_account (id,tenant_id,open_appid,name,source,checked_at) VALUES(?,?,?,?,?,NOW(6))`, id, tenant, target, g.name, g.source)
			return e
		})
		if !database.IsDuplicateKey(err, "uk_open_account_target") {
			return err
		}
	} else if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE open_account SET checked_at=NOW(6) WHERE tenant_id=? AND open_appid=?`, tenant, target)
	return err
}

type Group struct {
	ID        int64     `json:"id,string"`
	Name      string    `json:"name"`
	Source    string    `json:"source"`
	OpenAppID string    `json:"open_appid"`
	CheckedAt time.Time `json:"checked_at"`
}

type Relation struct {
	AppID         string     `json:"appid"`
	PrincipalName string     `json:"principal_name"`
	State         string     `json:"state"`
	OpenAppID     string     `json:"open_appid"`
	CheckedAt     *time.Time `json:"checked_at"`
	CheckFailed   bool       `json:"check_failed"`
	Allowed       bool       `json:"allowed"`
}

// List 只按当前成员可见的绑定计算分组和核实时间，所有者另可查看空组。
func (r *Repository) List(ctx context.Context, tenantID int64, apps []string, owner bool) ([]Group, []Relation, error) {
	groups, relations := []Group{}, []Relation{}
	visible := make(map[string]time.Time)
	if len(apps) > 0 {
		args := []any{tenantID}
		for _, app := range apps {
			args = append(args, app)
		}
		rows, err := r.db.QueryContext(ctx, `SELECT a.appid,a.principal_name,a.tenant_bound_at,
 COALESCE(JSON_CONTAINS(a.func_ids, IF(a.account_type=1,'24','25')),0),
 COALESCE(b.tenant_id,0),COALESCE(b.ownership,''),COALESCE(b.state,'unmanaged'),
 COALESCE(b.open_appid,''),b.checked_at,COALESCE(b.check_failed,0)
 FROM authorizer a LEFT JOIN open_account_binding b ON b.appid=CAST(a.appid AS BINARY) AND b.active=1
 WHERE a.tenant_id=? AND a.account_type IN (1,2) AND a.auth_status=1 AND a.tenant_bound_at IS NOT NULL
 AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at)
 AND CAST(a.appid AS BINARY) IN (?`+strings.Repeat(",?", len(apps)-1)+`) ORDER BY a.created_at,a.appid`, args...)
		if err != nil {
			return nil, nil, err
		}
		defer rows.Close() //nolint:errcheck // read-only cursor
		for rows.Next() {
			var rel Relation
			var bound time.Time
			var tid int64
			var generation string
			if err := rows.Scan(&rel.AppID, &rel.PrincipalName, &bound, &rel.Allowed, &tid, &generation, &rel.State, &rel.OpenAppID, &rel.CheckedAt, &rel.CheckFailed); err != nil {
				return nil, nil, err
			}
			if tid != 0 && (tid != tenantID || generation != strconv.FormatInt(bound.UnixMicro(), 10)) {
				rel.State, rel.OpenAppID, rel.CheckedAt, rel.CheckFailed = stateAfterTransfer(rel.State), "", nil, false
			}
			if rel.State == "bound" && rel.CheckedAt != nil && rel.CheckedAt.After(visible[rel.OpenAppID]) {
				visible[rel.OpenAppID] = *rel.CheckedAt
			}
			relations = append(relations, rel)
		}
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	if !owner && len(visible) == 0 {
		return groups, relations, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id,name,source,open_appid,checked_at FROM open_account WHERE tenant_id=? ORDER BY id`, tenantID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Name, &g.Source, &g.OpenAppID, &g.CheckedAt); err != nil {
			return nil, nil, err
		}
		if !owner {
			checked, ok := visible[g.OpenAppID]
			if !ok {
				continue
			}
			g.CheckedAt = checked
		}
		groups = append(groups, g)
	}
	return groups, relations, rows.Err()
}

func (r *Repository) Rename(ctx context.Context, tenantID, id int64, name string) error {
	result, err := r.db.ExecContext(ctx, `UPDATE open_account SET name=? WHERE tenant_id=? AND id=?`, name, tenantID, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		var exists int
		err = r.db.QueryRowContext(ctx, `SELECT 1 FROM open_account WHERE tenant_id=? AND id=?`, tenantID, id).Scan(&exists)
	}
	return err
}

// Delete 与 touchGroup 锁同一分组。等待同步提交后再读取当前绑定，保留历史版本。
func (r *Repository) Delete(ctx context.Context, tenantID, id int64) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后已结束
	var target string
	if err := tx.QueryRowContext(ctx, `SELECT open_appid FROM open_account WHERE tenant_id=? AND id=? FOR UPDATE`, tenantID, id).Scan(&target); err != nil {
		return err
	}

	rows, err := tx.QueryContext(ctx, `SELECT b.ownership,a.tenant_bound_at FROM open_account_binding b
 JOIN authorizer a ON b.appid=CAST(a.appid AS BINARY) AND a.tenant_id=b.tenant_id
 WHERE b.tenant_id=? AND b.open_appid=? AND b.active=1 AND b.state IN ('bound','pending')
 AND a.account_type IN (1,2) AND a.auth_status=1 AND a.tenant_bound_at IS NOT NULL
 AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at)`, tenantID, target)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var ownership string
		var bound time.Time
		if err := rows.Scan(&ownership, &bound); err != nil {
			return err
		}
		if ownership == strconv.FormatInt(bound.UnixMicro(), 10) {
			return ErrInUse
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM open_account WHERE tenant_id=? AND id=?`, tenantID, id); err != nil {
		return err
	}
	return tx.Commit()
}
