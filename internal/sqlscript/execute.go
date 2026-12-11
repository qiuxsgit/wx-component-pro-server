package sqlscript

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

type Summary struct {
	Executed int
	Ignored  int
}

// Execute holds a MySQL named lock on the same connection that executes each statement.
func Execute(ctx context.Context, db *sql.DB, expectedDatabase string, statements []Statement, out io.Writer) (summary Summary, err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return summary, errors.New("无法打开发布 SQL 会话")
	}
	defer func() { _ = conn.Close() }() //nolint:errcheck // 连接归还后 CLI 关闭池
	var database, mode string
	if err := conn.QueryRowContext(ctx, "SELECT DATABASE(), @@SESSION.sql_mode").Scan(&database, &mode); err != nil || database != expectedDatabase {
		return summary, errors.New("发布 SQL 的数据库与配置不符")
	}
	modes := strings.Split(mode, ",")
	if slices.Contains(modes, "ANSI_QUOTES") || slices.Contains(modes, "NO_BACKSLASH_ESCAPES") {
		return summary, errors.New("发布 SQL 不支持当前 SQL mode")
	}
	var locked int
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(CONCAT('wxcp:release:', SHA1(DATABASE())), 0)").Scan(&locked); err != nil || locked != 1 {
		return summary, errors.New("SQL release lock unavailable")
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var released int
		if releaseErr := conn.QueryRowContext(releaseCtx, "SELECT RELEASE_LOCK(CONCAT('wxcp:release:', SHA1(?)))", database).Scan(&released); err == nil && (releaseErr != nil || released != 1) {
			err = errors.New("SQL release lock lost")
		}
	}()

	for _, stmt := range statements {
		if stmt.Operation == CollisionCheck {
			rows, queryErr := conn.QueryContext(ctx, stmt.raw)
			if queryErr != nil {
				return summary, fmt.Errorf("SQL collision preflight failed: line=%d: %w", stmt.StartLine, queryErr)
			}
			hasCollision := rows.Next()
			rowsErr := rows.Err()
			_ = rows.Close() //nolint:errcheck // The connection is closed after the migration.
			if rowsErr != nil {
				return summary, fmt.Errorf("SQL collision preflight failed: line=%d: %w", stmt.StartLine, rowsErr)
			}
			if hasCollision {
				return summary, fmt.Errorf("SQL collision preflight found duplicate names: line=%d", stmt.StartLine)
			}
			summary.Executed++
			_, _ = fmt.Fprintf(out, "operation=%s line=%d mysql_code=0\n", stmt.Operation, stmt.StartLine)
			continue
		}
		_, execErr := conn.ExecContext(ctx, stmt.raw)
		var mysqlErr *mysql.MySQLError
		var code uint16
		if errors.As(execErr, &mysqlErr) {
			code = mysqlErr.Number
		}
		_, _ = fmt.Fprintf(out, "operation=%s line=%d mysql_code=%d\n", stmt.Operation, stmt.StartLine, code)
		switch {
		case execErr == nil:
			summary.Executed++
		case code == 1060 && stmt.Operation == AddColumn, code == 1061 && stmt.Operation == AddIndex:
			summary.Ignored++
		default:
			rollbackCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = conn.ExecContext(rollbackCtx, "ROLLBACK")
			cancel()
			return summary, fmt.Errorf("SQL 执行失败: operation=%s line=%d mysql_code=%d", stmt.Operation, stmt.StartLine, code)
		}
	}
	return summary, nil
}
