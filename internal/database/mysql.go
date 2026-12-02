// Package database 负责 MySQL 连接池的建立。
// 查询一律写在各域 repository 的纯 SQL 里，本包不含任何业务查询。
package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/go-sql-driver/mysql" // 注册 mysql 驱动

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
)

// Open 建立连接池并做一次连通性探测。
func Open(ctx context.Context, c config.DBConfig) (*sql.DB, error) {
	db, err := sql.Open("mysql", c.DSN())
	if err != nil {
		return nil, fmt.Errorf("database.Open: %w", err)
	}

	db.SetMaxOpenConns(50)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(time.Hour)

	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close() //nolint:errcheck // ping 已失败，连接池即将丢弃，关闭错误无意义
		return nil, fmt.Errorf("database.Open ping: %w", err)
	}
	return db, nil
}
