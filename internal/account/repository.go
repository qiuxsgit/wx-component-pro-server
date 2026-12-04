package account

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

// Repository 只做 SQL，不含业务判断。
type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// NewRepository 构造仓储。idgen 由上层共享注入。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

const accountColumns = `id, phone, nickname, password_hash, tenant_quota, status, session_version, last_login_at, last_login_ip, created_at, updated_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanAccount(row rowScanner) (*Account, error) {
	var a Account
	var quota sql.NullInt64
	err := row.Scan(&a.ID, &a.Phone, &a.Nickname, &a.PasswordHash, &quota, &a.Status, &a.SessionVersion,
		&a.LastLoginAt, &a.LastLoginIP, &a.CreatedAt, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if quota.Valid {
		q := int(quota.Int64)
		a.TenantQuota = &q
	}
	return &a, nil
}

func (r *Repository) getOne(ctx context.Context, op, where string, arg any) (*Account, error) {
	q := `SELECT ` + accountColumns + ` FROM account WHERE ` + where
	a, err := scanAccount(r.db.QueryRowContext(ctx, q, arg))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("account.Repository.%s: %w", op, err)
	}
	return a, err
}

// GetByID 取账号；不存在返回 ErrNotFound。
func (r *Repository) GetByID(ctx context.Context, id int64) (*Account, error) {
	return r.getOne(ctx, "GetByID", `id = ?`, id)
}

// GetByPhone 按手机号取账号；不存在返回 ErrNotFound。
func (r *Repository) GetByPhone(ctx context.Context, phone string) (*Account, error) {
	return r.getOne(ctx, "GetByPhone", `phone = ?`, phone)
}

// Create 插入账号。passwordHash 为空串表示没设密码。手机号已注册返回 ErrPhoneExists。
func (r *Repository) Create(ctx context.Context, phone, passwordHash, nickname string) (*Account, error) {
	const q = `INSERT INTO account
		(id, phone, password_hash, nickname, tenant_quota, status, last_login_ip, created_at, updated_at)
		VALUES (?, ?, ?, ?, NULL, ?, '', ?, ?)`

	now := time.Now()
	a := &Account{Phone: phone, PasswordHash: passwordHash, Nickname: nickname, Status: StatusActive, CreatedAt: now, UpdatedAt: now}
	err := r.ids.Insert(ctx, "account", func(id int64) error {
		if _, err := r.db.ExecContext(ctx, q, id, phone, passwordHash, nickname, StatusActive, now, now); err != nil {
			return err
		}
		a.ID = id
		return nil
	})
	switch {
	case err == nil:
		return a, nil
	case database.IsDuplicateKey(err, "uk_account_phone"):
		return nil, ErrPhoneExists
	default:
		return nil, fmt.Errorf("account.Repository.Create: %w", err)
	}
}

// GetOrCreateByPhone 给短信登录与平台代建用：有就取，没有就建一个没有密码的账号。
// 并发下两边都判定「不存在」时，后到者撞 uk_account_phone，回查拿到先到者建的那个。
// 第二个返回值表示本次是否新建。
func (r *Repository) GetOrCreateByPhone(ctx context.Context, phone string) (*Account, bool, error) {
	a, err := r.GetByPhone(ctx, phone)
	switch {
	case err == nil:
		return a, false, nil
	case !errors.Is(err, ErrNotFound):
		return nil, false, err
	}
	a, err = r.Create(ctx, phone, "", "")
	switch {
	case err == nil:
		return a, true, nil
	case errors.Is(err, ErrPhoneExists):
		a, err = r.GetByPhone(ctx, phone)
		if err != nil {
			return nil, false, fmt.Errorf("account.Repository.GetOrCreateByPhone 撞键回查: %w", err)
		}
		return a, false, nil
	default:
		return nil, false, err
	}
}

// 下面几个按 id 的 UPDATE 都不判断「行是否存在」：调用方总是先取到账号再改，
// 且本项目禁止用 RowsAffected 判断不存在（值没变时 MySQL 报 0 行变更）。

// UpdatePassword 以已验证的账号快照更新密码并吊销旧版本会话。
func (r *Repository) UpdatePassword(ctx context.Context, current *Account, passwordHash string) error {
	return r.updateCredential(ctx, current, "password_hash", passwordHash)
}

// UpdatePhone 以已验证的账号快照换号，保留账号 ID 并吊销旧版本会话。
func (r *Repository) UpdatePhone(ctx context.Context, current *Account, phone string) error {
	return r.updateCredential(ctx, current, "phone", phone)
}

func (r *Repository) updateCredential(ctx context.Context, current *Account, column, value string) error {
	result, err := r.db.ExecContext(ctx, `UPDATE account SET `+column+` = ?, session_version = session_version + 1, updated_at = ?
		WHERE id = ? AND phone = ? AND session_version = ? AND status = ?`,
		value, time.Now(), current.ID, current.Phone, current.SessionVersion, StatusActive)
	if database.IsDuplicateKey(err, "uk_account_phone") {
		return ErrPhoneExists
	}
	if err != nil {
		return fmt.Errorf("account.Repository.updateCredential: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("account.Repository.updateCredential: %w", err)
	}
	// 版本总会递增。零行表示快照已失效，不能据此判断账号是否存在。
	if updated == 0 {
		return ErrCredentialChanged
	}
	return nil
}

// UpdateNickname 保存账号昵称，空字符串清除昵称。
func (r *Repository) UpdateNickname(ctx context.Context, id int64, nickname string) error {
	return r.exec(ctx, "UpdateNickname",
		`UPDATE account SET nickname = ?, updated_at = ? WHERE id = ?`, nickname, time.Now(), id)
}

// SetStatus 在状态变化时推进会话版本，并返回变更前的版本供调用方清理。
func (r *Repository) SetStatus(ctx context.Context, id int64, status Status) (*int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("account.SetStatus 开事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // 事务已经提交时无需回滚
	var current Status
	var version int64
	err = tx.QueryRowContext(ctx, "SELECT status, session_version FROM account WHERE id=? FOR UPDATE", id).Scan(&current, &version)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, ErrNotFound
	case err != nil:
		return nil, fmt.Errorf("account.SetStatus 锁账号: %w", err)
	case current == status:
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE account SET status=?, session_version=session_version+1, updated_at=? WHERE id=?", status, time.Now(), id); err != nil {
		return nil, fmt.Errorf("account.SetStatus: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("account.SetStatus 提交: %w", err)
	}
	return &version, nil
}

// SetTenantQuota 设置该账号单独的创建额度；nil 表示回到全局值。
func (r *Repository) SetTenantQuota(ctx context.Context, id int64, quota *int) error {
	var v any // nil → SQL NULL
	if quota != nil {
		v = *quota
	}
	return r.exec(ctx, "SetTenantQuota",
		`UPDATE account SET tenant_quota = ?, updated_at = ? WHERE id = ?`, v, time.Now(), id)
}

// TouchLogin 记录本次登录时刻与来源 IP。失败不应阻断登录，由调用方决定是否忽略。
func (r *Repository) TouchLogin(ctx context.Context, id int64, ip string) error {
	now := time.Now()
	return r.exec(ctx, "TouchLogin",
		`UPDATE account SET last_login_at = ?, last_login_ip = ?, updated_at = ? WHERE id = ?`, now, ip, now, id)
}

func (r *Repository) exec(ctx context.Context, op, q string, args ...any) error {
	if _, err := r.db.ExecContext(ctx, q, args...); err != nil {
		return fmt.Errorf("account.Repository.%s: %w", op, err)
	}
	return nil
}

// ListFilter 是平台端账号列表的筛选条件。
type ListFilter struct {
	// PhonePrefix 非空时按手机号前缀匹配（走 uk_account_phone 索引）。
	PhonePrefix string
	Limit       int
	Offset      int
}

// List 分页列出账号，新建的在前。返回本页与总数。Limit 越界由调用方先校验。
func (r *Repository) List(ctx context.Context, f ListFilter) ([]*Account, int, error) {
	where, args := `1 = 1`, []any{}
	if f.PhonePrefix != "" {
		where += ` AND phone LIKE ?`
		args = append(args, f.PhonePrefix+"%")
	}

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM account WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("account.Repository.List count: %w", err)
	}

	q := `SELECT ` + accountColumns + ` FROM account WHERE ` + where + ` ORDER BY created_at DESC, id LIMIT ? OFFSET ?`
	rows, err := r.db.QueryContext(ctx, q, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("account.Repository.List: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor

	var out []*Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("account.Repository.List scan: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("account.Repository.List rows: %w", err)
	}
	return out, total, nil
}
