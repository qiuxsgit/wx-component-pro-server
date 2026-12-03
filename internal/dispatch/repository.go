package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

// Repository 只做 SQL，不碰明文密钥。
type Repository struct {
	*endpointRows
	db *sql.DB
}

// endpointRows runs the same operations on a pool (platform) or a transaction (tenant).
type endpointRows struct {
	db interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
		ExecContext(context.Context, string, ...any) (sql.Result, error)
	}
	ids *idgen.Generator
}

// NewRepository 构造仓储。idgen 由上层共享注入，不在此处新建。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, endpointRows: &endpointRows{db: db, ids: ids}}
}

// Get 按授权方 appid 取配置；无行返回 ErrNoEndpoint。
func (r *endpointRows) Get(ctx context.Context, appID string) (*Row, error) {
	return r.get(ctx, appID, nil)
}

func (r *endpointRows) GetForTenant(ctx context.Context, appID string, tenantID int64) (*Row, error) {
	return r.get(ctx, appID, &tenantID)
}

func (r *endpointRows) get(ctx context.Context, appID string, tenantID *int64) (*Row, error) {
	q := `SELECT id, authorizer_appid, url, secret_enc, enabled, public_only, created_at, updated_at
		FROM authorizer_endpoint WHERE authorizer_appid = ?`

	args := []any{appID}
	if tenantID != nil {
		q += " AND EXISTS (SELECT 1 FROM authorizer a WHERE a.appid=authorizer_endpoint.authorizer_appid AND a.tenant_id=?)"
		args = append(args, *tenantID)
	}
	var row Row
	err := r.db.QueryRowContext(ctx, q, args...).Scan(
		&row.ID, &row.AuthorizerAppID, &row.URL, &row.SecretEnc,
		&row.Enabled, &row.PublicOnly, &row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNoEndpoint
	}
	if err != nil {
		return nil, fmt.Errorf("dispatch.Repository.Get(%s): %w", appID, err)
	}
	return &row, nil
}

// Save 写入配置，返回是否是**新建**。
//
// 先查后写（按 .claude/rules/coding/database.md）：存在则 UPDATE 不取号，
// 不存在才取号 INSERT；并发下后到者撞 uk_authorizer_endpoint_appid，捕获后回查转 UPDATE。
//
// [重要] UPDATE 分支**不碰 secret_enc**，这是「首次创建才返回明文密钥」那条语义的落点：
// 调用方每次都可以带一个新生成的候选密钥进来，只有真的走了 INSERT 分支它才会落库，
// 于是 created=false 时那个候选密钥自然作废、也不必回滚。没有这条保证，两个管理员
// 同时给同一个新 appid 提交配置时，输的那个会拿到一个「界面上给了、库里没有」的密钥。
func (r *endpointRows) Save(ctx context.Context, row *Row, allowPrivate bool) (bool, error) {
	existing, err := r.Get(ctx, row.AuthorizerAppID)
	switch {
	case err == nil:
		return false, r.update(ctx, existing.ID, row, allowPrivate)
	case !errors.Is(err, ErrNoEndpoint):
		return false, fmt.Errorf("dispatch.Repository.Save 查重: %w", err)
	}

	now := time.Now()
	const insertQ = `INSERT INTO authorizer_endpoint
		(id, authorizer_appid, url, secret_enc, enabled, public_only, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`

	insertErr := r.ids.Insert(ctx, "authorizer_endpoint", func(id int64) error {
		if _, err := r.db.ExecContext(ctx, insertQ,
			id, row.AuthorizerAppID, row.URL, row.SecretEnc, row.Enabled, row.PublicOnly, now, now); err != nil {
			return err
		}
		row.ID = id
		row.CreatedAt = now
		row.UpdatedAt = now
		return nil
	})
	if insertErr == nil {
		return true, nil
	}

	// 判的是业务唯一键名而非裸 1062：主键冲突（PRIMARY）必须原样冒泡给 idgen 自愈。
	if !database.IsDuplicateKey(insertErr, "uk_authorizer_endpoint_appid") {
		return false, fmt.Errorf("dispatch.Repository.Save: %w", insertErr)
	}
	existing, err = r.Get(ctx, row.AuthorizerAppID)
	if err != nil {
		return false, fmt.Errorf("dispatch.Repository.Save 冲突后回查: %w", err)
	}
	return false, r.update(ctx, existing.ID, row, allowPrivate)
}

// update 只改 url / enabled / public_only。见 Save 的注释：这里不碰 secret_enc。
func (r *endpointRows) update(ctx context.Context, id int64, row *Row, allowPrivate bool) error {
	// Evaluate the stored policy under the UPDATE's row lock. An ordinary platform save
	// preserves the boundary even when the tenant changed the row after our initial Get.
	const q = `UPDATE authorizer_endpoint SET url = ?, enabled = ?,
        public_only = IF(?, FALSE, public_only OR ?), updated_at = ? WHERE id = ?`

	now := time.Now()
	if _, err := r.db.ExecContext(ctx, q, row.URL, row.Enabled, allowPrivate, row.PublicOnly, now, id); err != nil {
		return fmt.Errorf("dispatch.Repository.update(%d): %w", id, err)
	}
	row.ID = id
	row.UpdatedAt = now
	return nil
}

// SaveSecret 只覆盖密钥列，供重置密钥用。
//
// 单独一个方法而不是让 Save 顺带改：重置密钥与改地址是两次不同的运维动作，
// 合成一个写口会让「改地址顺手把密钥换了」变成一次可能的手滑。
// 配置不存在时返回 ErrNoEndpoint —— 没有地址的密钥无处可用。
func (r *endpointRows) SaveSecret(ctx context.Context, appID, secretEnc string) error {
	existing, err := r.Get(ctx, appID)
	if err != nil {
		return err
	}

	const q = `UPDATE authorizer_endpoint SET secret_enc = ?, updated_at = ? WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, secretEnc, time.Now(), existing.ID); err != nil {
		return fmt.Errorf("dispatch.Repository.SaveSecret(%s): %w", appID, err)
	}
	return nil
}

// Delete 删除配置。不存在时返回 ErrNoEndpoint —— 让调用方能把「本来就没有」
// 和「删掉了」区分开，而不是一律回成功。
func (r *endpointRows) Delete(ctx context.Context, appID string) error {
	existing, err := r.Get(ctx, appID)
	if err != nil {
		return err
	}
	if _, err := r.db.ExecContext(ctx,
		`DELETE FROM authorizer_endpoint WHERE id = ?`, existing.ID); err != nil {
		return fmt.Errorf("dispatch.Repository.Delete(%s): %w", appID, err)
	}
	return nil
}

// WithTenant holds the authorizer lock until both the mutation and its response read complete.
func (r *Repository) WithTenant(ctx context.Context, tid int64, appID string, mutate func(Store) error) error {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	var owner *int64
	err = tx.QueryRowContext(ctx, "SELECT tenant_id FROM authorizer WHERE appid=? FOR UPDATE", appID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return authorizer.ErrNotFound
	}
	if err != nil {
		return err
	}
	if owner == nil || *owner != tid {
		return authorizer.ErrNotFound
	}
	if err := mutate(&endpointRows{db: tx, ids: r.ids}); err != nil {
		return err
	}
	return tx.Commit()
}
