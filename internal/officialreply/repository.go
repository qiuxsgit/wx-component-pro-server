package officialreply

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

var ErrConflict = errors.New("规则已被其他成员修改，请刷新后重试")

type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository { return &Repository{db, ids} }

const readConfig = `SELECT COALESCE(r.version,0), COALESCE(r.enabled,1), r.rules
 FROM authorizer a LEFT JOIN official_reply r ON r.authorizer_appid=a.appid AND r.tenant_id=a.tenant_id
 WHERE a.tenant_id=? AND a.appid=? AND BINARY a.appid=? AND a.account_type=1`

func scanConfig(row *sql.Row) (Config, error) {
	cfg := Config{Rules: []Rule{}}
	var raw []byte
	err := row.Scan(&cfg.Version, &cfg.Enabled, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Config{}, tenant.ErrNotFound
	}
	if err == nil && raw != nil {
		err = json.Unmarshal(raw, &cfg.Rules)
	}
	return cfg, err
}

func (r *Repository) Get(ctx context.Context, tid int64, app string) (Config, error) {
	return scanConfig(r.db.QueryRowContext(ctx, readConfig, tid, app, app))
}

// Live 用投递时的租户快照核对当前归属，排除小程序、失效授权及已停用空间。
func (r *Repository) Live(ctx context.Context, tid int64, app, original string) (Config, error) {
	cfg, err := scanConfig(r.db.QueryRowContext(ctx, readConfig+`
 AND r.enabled=1 AND a.auth_status=1 AND (a.user_name='' OR BINARY a.user_name=?)
 AND EXISTS (SELECT 1 FROM tenant WHERE id=a.tenant_id AND status=1)`, tid, app, app, original))
	if errors.Is(err, tenant.ErrNotFound) {
		return Config{}, nil
	}
	return cfg, err
}

func (r *Repository) Save(ctx context.Context, tid int64, app string, cfg Config) (Config, error) {
	raw, err := json.Marshal(cfg.Rules)
	if err != nil {
		return Config{}, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return Config{}, err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后无操作
	// 先锁账号，让首次创建、并发编辑和迁移归属按同一个顺序执行。
	current, err := scanConfig(tx.QueryRowContext(ctx, readConfig+" FOR UPDATE", tid, app, app))
	if err != nil {
		return Config{}, err
	}
	if current.Version != cfg.Version {
		return Config{}, ErrConflict
	}
	cfg.Version++
	if current.Version == 0 {
		err = r.ids.Insert(ctx, "official_reply", func(id int64) error {
			_, err := tx.ExecContext(ctx, "INSERT INTO official_reply(id,tenant_id,authorizer_appid,version,enabled,rules) VALUES(?,?,?,?,?,?)", id, tid, app, cfg.Version, cfg.Enabled, raw)
			return err
		})
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE official_reply SET version=?,enabled=?,rules=? WHERE tenant_id=? AND authorizer_appid=?", cfg.Version, cfg.Enabled, raw, tid, app)
	}
	if err != nil {
		return Config{}, err
	}
	return cfg, tx.Commit()
}
