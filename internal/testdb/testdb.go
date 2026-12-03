// Package testdb 给集成测试提供连库、取号与清理助手。只应被 _test.go 引用。
//
// 跑法：WXC_TEST_DSN='user:pass@tcp(127.0.0.1:3306)/wxcp_test?parseTime=true&charset=utf8mb4&loc=Local'
// go test -tags integration ./internal/<pkg>/。目标库要先执行 sqls/full 与 sqls/develop。**不要指向生产库**。
package testdb

import (
	"context"
	"database/sql"
	"os"
	"testing"

	_ "github.com/go-sql-driver/mysql" // 注册 mysql 驱动

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

// DSNEnv 是集成测试读取的 DSN 环境变量名，与既有 dispatch / callback 集成测试一致。
const DSNEnv = "WXC_TEST_DSN"

// Open 连测试库；未设置 DSNEnv 时跳过当前测试。
func Open(t testing.TB) *sql.DB {
	t.Helper()
	dsn := os.Getenv(DSNEnv)
	if dsn == "" {
		t.Skipf("未设置 %s，跳过集成测试", DSNEnv)
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatalf("连不上测试库: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// IDGen 返回一个本地计数的取号器，起点是 tables 里最大 id + 1。
// 本地计数器每次从头数，不抬起点就会撞上一轮测试留下的主键。
//
// tables 只能是测试代码里的表名常量：表名不能参数化，这里是字符串拼接。
func IDGen(t testing.TB, db *sql.DB, tables ...string) *idgen.Generator {
	t.Helper()
	var maxID int64
	for _, tb := range tables {
		var m int64
		if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM ` + tb).Scan(&m); err != nil {
			t.Fatalf("读 %s 的 MAX(id) 失败: %v", tb, err)
		}
		if m > maxID {
			maxID = m
		}
	}
	return idgen.New(cache.NewLocal(), maxID+1, 1)
}

// Exec 执行一条清理或造数语句，失败即 Fatal。
func Exec(t testing.TB, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("执行 %q 失败: %v", query, err)
	}
}
