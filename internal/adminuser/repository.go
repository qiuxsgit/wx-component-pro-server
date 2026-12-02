package adminuser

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

// NewRepository 构造仓储。idgen 由上层共享注入，不在此处新建。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

const userColumns = `id, username, password_hash, last_login_at, last_login_ip, created_at, updated_at`

func scanUser(row *sql.Row) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash,
		&u.LastLoginAt, &u.LastLoginIP, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// GetByUsername 按用户名取账号；不存在返回 ErrNotFound。
func (r *Repository) GetByUsername(ctx context.Context, username string) (*User, error) {
	q := `SELECT ` + userColumns + ` FROM admin_user WHERE username = ?`

	u, err := scanUser(r.db.QueryRowContext(ctx, q, username))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("adminuser.Repository.GetByUsername: %w", err)
	}
	return u, err
}

// [已删除 Count] 它曾带着一句「setup 用它判断是不是已经建过管理员了」的注释，
// 但全仓没有任何调用方 —— 那句话断言了一条根本没人在守的不变量，比没有注释更坏。
//
// 没有改成「真的用它拒绝建第二个账号」，理由是那样只会换来一个同样守不住的守卫：
// Count 是非原子读，两个并发的 setup.Complete 都能读到 0 然后各建一个 ——
// 这正是本轮 A3 从 system_config 上拆掉的那种「读判断当并发裁判」的写法，
// 不该在隔壁重新造一个。真要钉死「只能有一行」，得给 admin_user 也加
// singleton 列 + 唯一键（DDL 改动，本轮范围外，已在验收清单登记）。
//
// 眼下这条不变量靠 setup.Complete 的顺序兜住：Validate 在建账号之前，
// 凭据填错不会留下账号；而写 system_config 是 insert-only 的，
// 抢输的那次初始化不会重新打开向导。

// Create 插入账号。用户名已存在返回 ErrUserExists。
func (r *Repository) Create(ctx context.Context, username, passwordHash string) (*User, error) {
	now := time.Now()
	const q = `INSERT INTO admin_user
		(id, username, password_hash, last_login_ip, created_at, updated_at)
		VALUES (?, ?, ?, '', ?, ?)`

	u := &User{Username: username, PasswordHash: passwordHash, CreatedAt: now, UpdatedAt: now}
	err := r.ids.Insert(ctx, "admin_user", func(id int64) error {
		if _, err := r.db.ExecContext(ctx, q, id, username, passwordHash, now, now); err != nil {
			return err
		}
		u.ID = id
		return nil
	})
	switch {
	case err == nil:
		return u, nil
	case database.IsDuplicateKey(err, "uk_admin_user_username"):
		return nil, ErrUserExists
	default:
		return nil, fmt.Errorf("adminuser.Repository.Create: %w", err)
	}
}

// TouchLogin 记录本次登录时刻与来源 IP，供排障。失败不应阻断登录，由调用方决定是否忽略。
func (r *Repository) TouchLogin(ctx context.Context, id int64, ip string) error {
	const q = `UPDATE admin_user SET last_login_at = ?, last_login_ip = ?, updated_at = ? WHERE id = ?`

	now := time.Now()
	if _, err := r.db.ExecContext(ctx, q, now, ip, now, id); err != nil {
		return fmt.Errorf("adminuser.Repository.TouchLogin(%d): %w", id, err)
	}
	return nil
}

// UpdatePassword 改写密码哈希。
//
// 只在初始化流程里用：初始化未完成时重跑 setup（比如上一次填错了服务商密钥），
// 管理员账号已经建出来了，此时按用户名覆盖密码而不是报「账号已存在」把人卡死。
// 能走到这里的前提是持有初始 token，所以覆盖是安全的。
func (r *Repository) UpdatePassword(ctx context.Context, id int64, passwordHash string) error {
	const q = `UPDATE admin_user SET password_hash = ?, updated_at = ? WHERE id = ?`

	if _, err := r.db.ExecContext(ctx, q, passwordHash, time.Now(), id); err != nil {
		return fmt.Errorf("adminuser.Repository.UpdatePassword(%d): %w", id, err)
	}
	return nil
}
