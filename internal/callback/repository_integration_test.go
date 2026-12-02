//go:build integration

package callback_test

import (
	"context"
	"database/sql"
	"os"
	"sync"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

// 本文件专盯 InsertOrReclaim 的四条撞键分支与那条 CAS 抢占 —— 它们全在 SQL 里，
// 内存 fake 证明不了任何事（撞唯一键、RowsAffected 的语义都是数据库行为）。
//
// 跑法：
//
//	WXC_TEST_DSN='user:pass@tcp(127.0.0.1:3306)/wx_component_pro_test?parseTime=true&charset=utf8mb4&loc=Local' \
//	  go test -tags integration ./internal/callback/
//
// 目标库要先跑过 sqls/develop/develop.sql。**不要指向生产库**：
// 每个用例都会按自己的幂等键前缀清行。

// testDSNEnv 是测试库连接串的环境变量名。没配就整包跳过 ——
// 让 `go test -tags integration ./...` 在没有库的机器上是跳过而不是红。
const testDSNEnv = "WXC_TEST_DSN"

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv(testDSNEnv)
	if dsn == "" {
		t.Skipf("未设置 %s，跳过集成测试", testDSNEnv)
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

// newIntegrationRepo 建一个真连库的仓储，并把本用例可能留下的行先清掉。
// 取号走 local 计数器不行（它从 1 开始会撞满整张表的主键），所以按当前 MAX(id) 起步。
func newIntegrationRepo(t *testing.T, db *sql.DB, keyPrefix string) *callback.Repository {
	t.Helper()

	clean := func() {
		if _, err := db.Exec(
			`DELETE FROM callback_event WHERE idempotency_key LIKE ?`, keyPrefix+"%"); err != nil {
			t.Fatalf("清理测试行失败: %v", err)
		}
	}
	clean()
	t.Cleanup(clean)

	var maxID int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM callback_event`).Scan(&maxID); err != nil {
		t.Fatalf("读 MAX(id) 失败: %v", err)
	}
	// offset 从 MAX(id)+1 起：local 计数器每次测试从 0 开始 INCR，
	// 不抬起点就会撞上已有行的主键。
	return callback.NewRepository(db, idgen.New(cache.NewLocal(), maxID+1, 1))
}

func newTestEvent(key string, status int8) *callback.Event {
	return &callback.Event{
		Source:          callback.SourceAuthorizer,
		AuthorizerAppID: "wxintegration0001",
		MsgType:         "text",
		IdempotencyKey:  key,
		RawEncrypted:    "ciphertext-placeholder",
		Payload:         []byte(`{"MsgType":"text"}`),
		ProcessStatus:   status,
		ReceivedAt:      time.Now(),
	}
}

// 首次插入 → ModeFresh，且 id 被回填。
func TestInsertOrReclaimFreshInsert(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db, "itest-fresh:")
	ctx := context.Background()

	e := newTestEvent("itest-fresh:1", callback.StatusReceived)
	mode, err := repo.InsertOrReclaim(ctx, e)
	if err != nil {
		t.Fatalf("InsertOrReclaim() error = %v", err)
	}
	if mode != callback.ModeFresh {
		t.Fatalf("mode = %v, want ModeFresh", mode)
	}
	if e.ID == 0 {
		t.Fatal("Event.ID 没被回填")
	}
}

// 撞键后的四条分支：received / succeeded / skipped 一律 ModeSkip，
// 只有 failed 才 ModeReclaimed 并复用原行 id。
func TestInsertOrReclaimBranchesByExistingStatus(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	tests := []struct {
		name     string
		existing int8
		want     callback.InsertMode
	}{
		{"原行 received → 跳过（分不清在处理中还是残行，跳过是安全的一侧）",
			callback.StatusReceived, callback.ModeSkip},
		{"原行 succeeded → 跳过", callback.StatusSucceeded, callback.ModeSkip},
		{"原行 skipped → 跳过", callback.StatusSkipped, callback.ModeSkip},
		{"原行 failed → 复用重来", callback.StatusFailed, callback.ModeReclaimed},
	}

	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prefix := "itest-branch" + string(rune('a'+i)) + ":"
			repo := newIntegrationRepo(t, db, prefix)
			key := prefix + "1"

			first := newTestEvent(key, tc.existing)
			if mode, err := repo.InsertOrReclaim(ctx, first); err != nil || mode != callback.ModeFresh {
				t.Fatalf("预置行失败: mode = %v, err = %v", mode, err)
			}
			// 预置行的 process_error 也要有值，才验得出 reclaim 会把它清空。
			if _, err := db.Exec(
				`UPDATE callback_event SET process_error = ? WHERE id = ?`,
				"上一次的失败原因", first.ID); err != nil {
				t.Fatalf("预置 process_error 失败: %v", err)
			}

			second := newTestEvent(key, callback.StatusReceived)
			mode, err := repo.InsertOrReclaim(ctx, second)
			if err != nil {
				t.Fatalf("第二次 InsertOrReclaim() error = %v", err)
			}
			if mode != tc.want {
				t.Fatalf("mode = %v, want %v", mode, tc.want)
			}

			if tc.want != callback.ModeReclaimed {
				return
			}
			// 复用的是**原来那一行**，不是新插一行。
			if second.ID != first.ID {
				t.Fatalf("Event.ID = %d, want 原行 id %d", second.ID, first.ID)
			}
			var n int
			if err := db.QueryRow(
				`SELECT COUNT(*) FROM callback_event WHERE idempotency_key = ?`, key).Scan(&n); err != nil {
				t.Fatalf("统计行数失败: %v", err)
			}
			if n != 1 {
				t.Fatalf("行数 = %d, want 1（复用不该多插一行）", n)
			}
			// CAS 把状态挪回 received 并清空错误 —— 不清的话下一次处理成功后
			// 那句旧的失败原因会留在界面上。
			var status int8
			var processErr string
			if err := db.QueryRow(
				`SELECT process_status, process_error FROM callback_event WHERE id = ?`,
				first.ID).Scan(&status, &processErr); err != nil {
				t.Fatalf("回查失败: %v", err)
			}
			if status != callback.StatusReceived {
				t.Fatalf("process_status = %d, want StatusReceived", status)
			}
			if processErr != "" {
				t.Fatalf("process_error = %q, want 空（CAS 应清空）", processErr)
			}
		})
	}
}

// CAS 并发抢占：N 个「重推」同时到达同一条 failed 行，
// **只有一个**能拿到 ModeReclaimed，其余全是 ModeSkip。
//
// 这是这段 SQL 唯一真正难写对的地方，也是全仓唯一允许用 RowsAffected 判命中的理由 ——
// 没有它，多实例部署下一条重推会被两台机器同时处理。
func TestInsertOrReclaimCASAllowsOnlyOneWinner(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db, "itest-cas:")
	ctx := context.Background()

	const key = "itest-cas:1"
	first := newTestEvent(key, callback.StatusFailed)
	if mode, err := repo.InsertOrReclaim(ctx, first); err != nil || mode != callback.ModeFresh {
		t.Fatalf("预置 failed 行失败: mode = %v, err = %v", mode, err)
	}

	const racers = 8
	modes := make([]callback.InsertMode, racers)
	errs := make([]error, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			modes[i], errs[i] = repo.InsertOrReclaim(ctx, newTestEvent(key, callback.StatusReceived))
		}(i)
	}
	close(start)
	wg.Wait()

	var reclaimed, skipped int
	for i := range modes {
		if errs[i] != nil {
			t.Fatalf("第 %d 个并发调用 error = %v", i, errs[i])
		}
		switch modes[i] {
		case callback.ModeReclaimed:
			reclaimed++
		case callback.ModeSkip:
			skipped++
		default:
			t.Fatalf("第 %d 个并发调用 mode = %v, want Reclaimed 或 Skip", i, modes[i])
		}
	}
	if reclaimed != 1 {
		t.Fatalf("抢到的数量 = %d, want 恰好 1（否则同一条消息会被处理多次）", reclaimed)
	}
	if skipped != racers-1 {
		t.Fatalf("跳过的数量 = %d, want %d", skipped, racers-1)
	}
}

// 状态筛选要能筛出 skipped —— 管理端「有商户漏配下推」那条告警全靠它。
func TestListFiltersSkippedStatus(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db, "itest-list:")
	ctx := context.Background()

	e := newTestEvent("itest-list:1", callback.StatusSkipped)
	if _, err := repo.InsertOrReclaim(ctx, e); err != nil {
		t.Fatalf("InsertOrReclaim() error = %v", err)
	}

	skipped := callback.StatusSkipped
	got, err := repo.List(ctx, callback.ListFilter{
		AuthorizerAppID: "wxintegration0001",
		Status:          &skipped,
		Limit:           10,
	})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	var found bool
	for _, row := range got {
		if row.ID == e.ID {
			found = true
			if row.ProcessStatus != callback.StatusSkipped {
				t.Fatalf("process_status = %d, want StatusSkipped", row.ProcessStatus)
			}
		}
	}
	if !found {
		t.Fatal("按 status=3 筛不出刚插入的那行")
	}
}
