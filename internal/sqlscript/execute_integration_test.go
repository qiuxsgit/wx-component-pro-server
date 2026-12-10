//go:build integration

package sqlscript

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestReleaseSQLRetryAndStop(t *testing.T) {
	db := testdb.Open(t)
	var name string
	if err := db.QueryRow("SELECT DATABASE()").Scan(&name); err != nil {
		t.Fatal(err)
	}
	const table = "release_sql_exec_test"
	testdb.Exec(t, db, "DROP TABLE IF EXISTS "+table)
	t.Cleanup(func() { testdb.Exec(t, db, "DROP TABLE IF EXISTS "+table) })
	if _, err := Execute(t.Context(), db, name+"_wrong", nil, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted a mismatched database")
	}
	stmts, err := Split([]byte(`CREATE TABLE IF NOT EXISTS release_sql_exec_test (id BIGINT PRIMARY KEY);
ALTER TABLE release_sql_exec_test ADD COLUMN label VARCHAR(50) NOT NULL DEFAULT 'a;b', ALGORITHM=INSTANT;
ALTER TABLE release_sql_exec_test ADD KEY idx_label (label);`))
	if err != nil {
		t.Fatal(err)
	}
	for _, expectedIgnored := range []int{0, 2} {
		summary, err := Execute(t.Context(), db, name, stmts, &bytes.Buffer{})
		if err != nil || summary.Ignored != expectedIgnored || summary.Executed != 3-expectedIgnored {
			t.Fatalf("execute: %+v, %v", summary, err)
		}
	}
	stmts, err = Split([]byte("-- invalid SQL below\nUPDATE release_sql_exec_test SET invalid_column='private-data';\nDROP TABLE release_sql_exec_test;"))
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	_, err = Execute(t.Context(), db, name, stmts, &output)
	if err == nil || !strings.Contains(err.Error(), "line=2 mysql_code=1054") || strings.Contains(output.String(), "private-data") {
		t.Fatalf("expected a sanitized source line and MySQL code, got %v, %q", err, &output)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil {
		t.Fatalf("statement after failure was executed: %v", err)
	}
	db.SetMaxOpenConns(2) // Use the same available connection after the executor returns it.
	partial, err := Split([]byte(`START TRANSACTION;
INSERT INTO release_sql_exec_test (id) VALUES (1);
UPDATE release_sql_exec_test SET invalid_column=0;
COMMIT;`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(t.Context(), db, name, partial, &output); err == nil {
		t.Fatal("expected migration transaction error")
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial migration remained visible on a returned connection: count=%d err=%v", count, err)
	}
	db.SetMaxOpenConns(0)

	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var locked int
	if err := conn.QueryRowContext(t.Context(), "SELECT GET_LOCK(CONCAT('wxcp:release:', SHA1(DATABASE())), 0)").Scan(&locked); err != nil || locked != 1 {
		t.Fatalf("could not hold release lock: %d, %v", locked, err)
	}
	defer func() { _, _ = conn.ExecContext(context.Background(), "SELECT RELEASE_ALL_LOCKS()") }()
	if _, err := Execute(t.Context(), db, name, stmts, &output); err == nil || !strings.Contains(err.Error(), "lock") {
		t.Fatalf("another release was allowed while the DB lock is held: %v", err)
	}
}
