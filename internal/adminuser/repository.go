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

// Repository 持久化管理员账号。
type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// NewRepository 构造仓储。idgen 由上层共享注入，不在此处新建。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

const userColumns = `id, username, password_hash, status, role, session_version, last_login_at, last_login_ip, created_at, updated_at`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Status, &u.Role, &u.SessionVersion,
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

const insertUser = `INSERT INTO admin_user
	(id, username, password_hash, role, last_login_ip, created_at, updated_at)
	VALUES (?, ?, ?, ?, '', ?, ?)`

// Create 插入子管理员。用户名已存在返回 ErrUserExists。
func (r *Repository) Create(ctx context.Context, username, passwordHash string) (*User, error) {
	now := time.Now()

	u := &User{Status: 1, Role: RoleAdmin, Username: username, PasswordHash: passwordHash, CreatedAt: now, UpdatedAt: now}
	err := r.ids.Insert(ctx, "admin_user", func(id int64) error {
		if _, err := r.db.ExecContext(ctx, insertUser, id, username, passwordHash, RoleAdmin, now, now); err != nil {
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

// InitializeOwner 在初始化事务中创建总管理员，或在恢复配置时重置其密码。
func (r *Repository) InitializeOwner(ctx context.Context, tx *sql.Tx, username, hash string) error {
	var id int64
	var matches bool
	err := tx.QueryRowContext(ctx,
		"SELECT id, username = ? FROM admin_user WHERE owner_marker = 1 FOR UPDATE", username).Scan(&id, &matches)
	switch {
	case err == nil:
		if !matches {
			return ErrOwnerRequired
		}
		_, err = tx.ExecContext(ctx, `UPDATE admin_user SET password_hash = ?,
			session_version = session_version + 1, updated_at = NOW(6) WHERE id = ?`, hash, id)
		return err
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}

	err = tx.QueryRowContext(ctx, "SELECT id FROM admin_user WHERE username = ? FOR UPDATE", username).Scan(&id)
	switch {
	case err == nil:
		_, err = tx.ExecContext(ctx, `UPDATE admin_user SET password_hash = ?, role = ?, status = 1,
			session_version = session_version + 1, updated_at = NOW(6) WHERE id = ?`, hash, RoleOwner, id)
	case errors.Is(err, sql.ErrNoRows):
		now := time.Now()
		err = r.ids.Insert(ctx, "admin_user", func(newID int64) error {
			id = newID
			_, insertErr := tx.ExecContext(ctx, insertUser, id, username, hash, RoleOwner, now, now)
			return insertErr
		})
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE admin_user SET status = 0, session_version = session_version + 1,
		updated_at = NOW(6) WHERE status = 1 AND id <> ?`, id)
	return err
}

// Update 修改状态或密码。返回提交前的会话版本供清理，状态未变时返回 nil。
func (r *Repository) Update(ctx context.Context, id int64, status *int, hash string) (*int64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后事务已关闭

	var currentStatus int
	var oldVersion int64
	var role Role
	err = tx.QueryRowContext(ctx, "SELECT status, session_version, role FROM admin_user WHERE id = ? FOR UPDATE", id).Scan(&currentStatus, &oldVersion, &role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != nil {
		if *status == 0 && role == RoleOwner {
			return nil, ErrCannotDisable
		}
		if *status == currentStatus {
			return nil, nil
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
