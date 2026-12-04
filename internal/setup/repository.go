package setup

import (
	"context"
	"database/sql"
	"fmt"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/systemconfig"
)

// Repository 把服务商配置与所有者账号写入同一个初始化事务。
type Repository struct {
	db     *sql.DB
	users  *adminuser.Repository
	config *systemconfig.Repository
}

func NewRepository(db *sql.DB, users *adminuser.Repository, config *systemconfig.Repository) *Repository {
	return &Repository{db: db, users: users, config: config}
}

func (r *Repository) Initialize(ctx context.Context, username, hash string, row *systemconfig.Row) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后事务已关闭。

	// 单行配置的唯一键先裁决并发初始化，输掉的请求不会触及账号。
	if err := r.config.CreateInTx(ctx, tx, row); err != nil {
		return fmt.Errorf("初始化配置: %w", err)
	}
	if err := r.users.InitializeOwner(ctx, tx, username, hash); err != nil {
		return fmt.Errorf("初始化所有者: %w", err)
	}
	return tx.Commit()
}
