package sqlscript

import "testing"

func TestSplitPreservesNativeMySQLSyntaxAndComments(t *testing.T) {
	src := "CREATE TABLE IF NOT EXISTS t (id BIGINT PRIMARY KEY COMMENT '主键', n INT CHECK (n>=0), note VARCHAR(80) DEFAULT 'a;b' COMMENT '用户''说明,()') COMMENT='业务表';\nALTER TABLE t ADD COLUMN more INT DEFAULT 0 COMMENT '新增字段';"
	statements, err := Split([]byte(src))
	if err != nil || len(statements) != 2 {
		t.Fatalf("native SQL could not be split: count=%d err=%v", len(statements), err)
	}
	if statements[0].Operation != CreateTable || statements[1].Operation != AddColumn || statements[0].raw+";\n"+statements[1].raw+";" != src {
		t.Fatal("SQL operation labels or original bytes changed")
	}
}

func TestSplitLeavesSyntaxValidationToMySQL(t *testing.T) {
	statements, err := Split([]byte("CREATE TABLE broken (id INT) DEFAULT ENGINE=InnoDB; SELECT 1;"))
	if err != nil || len(statements) != 2 {
		t.Fatal("splitting unexpectedly applied a SQL grammar allowlist")
	}
}

func TestSplitPreservesExecutableMySQLComments(t *testing.T) {
	src := "/*!80000 SET @note='a;b' */;"
	statements, err := Split([]byte(src))
	if err != nil || len(statements) != 1 || statements[0].raw+";" != src {
		t.Fatal("executable MySQL comment was dropped or rewritten")
	}
}

func TestSplitKeepsSemicolonsInsideQuotesAndComments(t *testing.T) {
	src := `-- ignored;
UPDATE t SET note='one;two\'three' WHERE id=1; /* ignored; */
ALTER TABLE t ADD COLUMN note VARCHAR(80) DEFAULT "a;b" COMMENT "双引号";`
	statements, err := Split([]byte(src))
	if err != nil || len(statements) != 2 || statements[0].StartLine != 2 || statements[1].StartLine != 3 {
		t.Fatalf("statement boundaries or source lines changed: count=%d err=%v", len(statements), err)
	}
	if statements, err = Split([]byte("-- empty\n/* only comments */ # end\n")); err != nil || len(statements) != 0 {
		t.Fatal("comment-only SQL must be empty")
	}
}

func TestSplitNeverLabelsCompoundAlterAsIgnorableDuplicate(t *testing.T) {
	for _, src := range []string{
		"ALTER TABLE t ADD COLUMN a INT DEFAULT 0, ADD COLUMN b INT DEFAULT 0;",
		"ALTER TABLE t ADD COLUMN a INT DEFAULT 0, ADD COLUMN b INT DEFAULT 0, ALGORITHM=INSTANT;",
		"ALTER TABLE t ADD INDEX a (id), ADD INDEX b (name);",
		"ALTER TABLE t ADD COLUMN (a INT, b INT);",
		"ALTER TABLE t ADD COLUMN a INT /*!80000 , ADD COLUMN b INT */;",
		"ALTER TABLE t ADD INDEX a (id) /*!80000 , ADD INDEX b (name) */;",
	} {
		statements, err := Split([]byte(src))
		if err != nil || len(statements) != 1 || statements[0].Operation == AddColumn || statements[0].Operation == AddIndex {
			t.Fatal("compound ALTER could have an error ignored as a single repeated ADD")
		}
	}
	for _, src := range []string{"ALTER TABLE t ADD INDEX a (id,name);", "ALTER TABLE t ADD UNIQUE KEY a (id,name);"} {
		statements, err := Split([]byte(src))
		if err != nil || len(statements) != 1 || statements[0].Operation != AddIndex {
			t.Fatal("compound index must remain one ADD operation")
		}
	}
}

func TestSplitClassifiesAddColumnWithInstantAlgorithm(t *testing.T) {
	statements, err := Split([]byte("ALTER TABLE account ADD COLUMN nickname VARCHAR(40) NOT NULL DEFAULT '', ALGORITHM=INSTANT;"))
	if err != nil || len(statements) != 1 || statements[0].Operation != AddColumn {
		t.Fatalf("ADD COLUMN with ALGORITHM=INSTANT: %+v, %v", statements, err)
	}
}

func TestSplitRejectsUnterminatedFileWithoutPartialStatements(t *testing.T) {
	for _, src := range []string{"CREATE TABLE first_table (id INT); SELECT 'unclosed", "SELECT 1; /* unclosed", "CREATE TABLE t (id INT;"} {
		if statements, err := Split([]byte(src)); err == nil || len(statements) != 0 {
			t.Fatal("unterminated SQL returned partial statements")
		}
	}
}

func TestSplitClassifiesPlatformAdminRoleAlter(t *testing.T) {
	src := `ALTER TABLE admin_user ADD COLUMN role VARCHAR(8) NOT NULL DEFAULT 'admin';
ALTER TABLE admin_user ADD COLUMN owner_marker TINYINT GENERATED ALWAYS AS (CASE WHEN role = 'owner' THEN 1 ELSE NULL END) VIRTUAL;
ALTER TABLE admin_user ADD UNIQUE KEY uk_admin_user_owner (owner_marker);`
	statements, err := Split([]byte(src))
	if err != nil || len(statements) != 3 {
		t.Fatalf("split role migration: count=%d err=%v", len(statements), err)
	}
	for i, want := range []Operation{AddColumn, AddColumn, AddIndex} {
		if statements[i].Operation != want {
			t.Errorf("statement %d operation = %v, want %v", i, statements[i].Operation, want)
		}
	}
}
