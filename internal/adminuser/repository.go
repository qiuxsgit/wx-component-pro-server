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

// Repository 持久化管理员账号，并在事务内保护可用账号数量。
type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// NewRepository 构造仓储。idgen 由上层共享注入，不在此处新建。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

const userColumns = `id, username, password_hash, status, session_version, last_login_at, last_login_ip, created_at, updated_at`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Status, &u.SessionVersion,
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

func (r *Repository) GetByID(ctx context.Context, id int64) (*User, error) {
	return scanUser(r.db.QueryRowContext(ctx, "SELECT "+userColumns+" FROM admin_user WHERE id = ?", id))
}

func (r *Repository) List(ctx context.Context) ([]User, error) {
	rows, err := r.db.QueryContext(ctx, "SELECT "+userColumns+" FROM admin_user ORDER BY created_at, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	users := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, *u)
	}
	return users, rows.Err()
}

// Create 插入账号。用户名已存在返回 ErrUserExists。
func (r *Repository) Create(ctx context.Context, username, passwordHash string) (*User, error) {
	now := time.Now()
	const q = `INSERT INTO admin_user
		(id, username, password_hash, last_login_ip, created_at, updated_at)
		VALUES (?, ?, ?, '', ?, ?)`

	u := &User{Status: 1, Username: username, PasswordHash: passwordHash, CreatedAt: now, UpdatedAt: now}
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
	const q = `UPDATE admin_user SET password_hash = ?, session_version = session_version + 1, updated_at = ? WHERE id = ?`

	if _, err := r.db.ExecContext(ctx, q, passwordHash, time.Now(), id); err != nil {
		return fmt.Errorf("adminuser.Repository.UpdatePassword(%d): %w", id, err)
	}
	return nil
}

// Update 修改状态或密码。返回提交前的会话版本供清理，状态未变时返回 nil。
func (r *Repository) Update(ctx context.Context, actorID, id int64, status *int, hash string) (*int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后事务已关闭

	var activeCount int
	if status != nil && *status == 0 {
		if actorID == id {
			return nil, ErrCannotDisable
		}
		// 所有停用操作按主键顺序锁住当前可用账号，直到更新提交。
		rows, err := tx.QueryContext(ctx, "SELECT id FROM admin_user WHERE status = 1 ORDER BY id FOR UPDATE")
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			activeCount++
		}
		// Next 读到末尾时会关闭游标并保留错误。
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	var currentStatus int
	var oldVersion int64
	err = tx.QueryRowContext(ctx, "SELECT status, session_version FROM admin_user WHERE id = ? FOR UPDATE", id).Scan(&currentStatus, &oldVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != nil {
		if *status == currentStatus {
			return nil, nil
		}
		if *status == 0 && activeCount <= 1 {
			return nil, ErrCannotDisable
		}
		_, err = tx.ExecContext(ctx, "UPDATE admin_user SET status = ?, session_version = session_version + 1, updated_at = NOW(6) WHERE id = ?", *status, id)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE admin_user SET password_hash = ?, session_version = session_version + 1, updated_at = NOW(6) WHERE id = ?", hash, id)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &oldVersion, nil
}
