package systemconfig

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

// singletonValue 是 singleton 列的恒定值，配合 uk_system_config_singleton 把表钉成单行。
const singletonValue = "X"

// Repository 只做 SQL，不含业务判断，也不碰明文。
type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// NewRepository 构造仓储。idgen 由上层共享注入，不在此处新建。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

// Get 取唯一那一行；无行返回 ErrNotInitialized。
func (r *Repository) Get(ctx context.Context) (*Row, error) {
	const q = `SELECT id, component_appid, app_secret_enc, token_enc, encoding_aes_key_enc,
		initialized_at, created_at, updated_at
		FROM system_config WHERE singleton = ?`

	var row Row
	err := r.db.QueryRowContext(ctx, q, singletonValue).Scan(
		&row.ID, &row.ComponentAppID, &row.AppSecretEnc, &row.TokenEnc,
		&row.EncodingAESKeyEnc, &row.InitializedAt, &row.CreatedAt, &row.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotInitialized
	}
	if err != nil {
		return nil, fmt.Errorf("systemconfig.Repository.Get: %w", err)
	}
	return &row, nil
}

// insertQ 是两条写路径共用的插入语句。
const insertQ = `INSERT INTO system_config
	(id, singleton, component_appid, app_secret_enc, token_enc, encoding_aes_key_enc,
	 initialized_at, created_at, updated_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`

// Create 是**初始化专用**的 insert-only 写入：只 INSERT，撞
// uk_system_config_singleton 时返回 ErrAlreadyInitialized，**绝不回查转 UPDATE**。
//
// [重要] 它与 Save 的区别是本文件里最要紧的一条，不要"顺手合并"：
//
//   - Create 用于**首次初始化**（setup 向导）。这里唯一键就是并发裁判：
//     两个实例同时走完向导时，只有一个能 INSERT 成功，另一个必须失败并把
//     ErrAlreadyInitialized 一路上抛。若这里回查转 UPDATE（Save 的做法），
//     两次 Complete 会交错成 Save(A) → Save(B) → Assemble(B) → Assemble(A)，
//     结果是该实例库里存 B、内存跑 A，且 cur != nil 后永不自愈，只能重启。
//   - Save 用于**改凭据**（换 AppSecret / 轮换 EncodingAESKey 之类的后续端点）。
//     那种场景下"已经有一行"是前提而不是冲突，所以它先查后写、撞键回查转 UPDATE。
//
// 一句话：Create 问的是"我是不是第一个"，Save 问的是"把这行改成这样"。
func (r *Repository) Create(ctx context.Context, row *Row) error {
	return r.create(ctx, row, r.db.ExecContext)
}

// CreateInTx 在调用者的事务中插入唯一的服务商配置。
func (r *Repository) CreateInTx(ctx context.Context, tx *sql.Tx, row *Row) error {
	return r.create(ctx, row, tx.ExecContext)
}

func (r *Repository) create(ctx context.Context, row *Row, exec func(context.Context, string, ...any) (sql.Result, error)) error {
	now := time.Now()

	err := r.ids.Insert(ctx, "system_config", func(id int64) error {
		if _, err := exec(ctx, insertQ,
			id, singletonValue, row.ComponentAppID, row.AppSecretEnc, row.TokenEnc,
			row.EncodingAESKeyEnc, row.InitializedAt, now, now); err != nil {
			return err
		}
		row.ID = id
		row.CreatedAt = now
		row.UpdatedAt = now
		return nil
	})
	switch {
	case err == nil:
		return nil
	// 判的是业务唯一键名而非裸 1062：主键冲突（PRIMARY）必须原样冒泡给 idgen 自愈，
	// 一起吞掉会把"取号撞车"说成"系统已初始化"。
	case database.IsDuplicateKey(err, "uk_system_config_singleton"):
		return ErrAlreadyInitialized
	default:
		return fmt.Errorf("systemconfig.Repository.Create: %w", err)
	}
}

// Save 覆盖写入配置。先查后写：存在则 UPDATE（不取号），不存在才取号 INSERT。
// 并发下两个实例可能同时判定「不存在」，后到者撞 uk_system_config_singleton，
// 捕获后回查转 UPDATE。
//
// [重要] 初始化**不要**走这里，走 Create —— 两者的适用场景与并发语义见 Create 的注释。
// 保留 Save 是为将来的「改凭据」端点：那时"表里已有一行"是前提而非冲突。
func (r *Repository) Save(ctx context.Context, row *Row) error {
	now := time.Now()

	existing, err := r.Get(ctx)
	switch {
	case err == nil:
		return r.update(ctx, existing.ID, row, now)
	case !errors.Is(err, ErrNotInitialized):
		return fmt.Errorf("systemconfig.Repository.Save 查重: %w", err)
	}

	insertErr := r.ids.Insert(ctx, "system_config", func(id int64) error {
		if _, err := r.db.ExecContext(ctx, insertQ,
			id, singletonValue, row.ComponentAppID, row.AppSecretEnc, row.TokenEnc,
			row.EncodingAESKeyEnc, row.InitializedAt, now, now); err != nil {
			return err
		}
		row.ID = id
		row.CreatedAt = now
		row.UpdatedAt = now
		return nil
	})
	if insertErr == nil {
		return nil
	}

	// 判的是业务唯一键名而非裸 1062，否则会把主键冲突一起吞掉。
	if !database.IsDuplicateKey(insertErr, "uk_system_config_singleton") {
		return fmt.Errorf("systemconfig.Repository.Save: %w", insertErr)
	}
	existing, err = r.Get(ctx)
	if err != nil {
		return fmt.Errorf("systemconfig.Repository.Save 冲突后回查: %w", err)
	}
	return r.update(ctx, existing.ID, row, now)
}

func (r *Repository) update(ctx context.Context, id int64, row *Row, now time.Time) error {
	const q = `UPDATE system_config SET component_appid = ?, app_secret_enc = ?, token_enc = ?,
		encoding_aes_key_enc = ?, initialized_at = ?, updated_at = ? WHERE id = ?`

	if _, err := r.db.ExecContext(ctx, q,
		row.ComponentAppID, row.AppSecretEnc, row.TokenEnc, row.EncodingAESKeyEnc,
		row.InitializedAt, now, id); err != nil {
		return fmt.Errorf("systemconfig.Repository.update(%d): %w", id, err)
	}
	row.ID = id
	row.UpdatedAt = now
	return nil
}
