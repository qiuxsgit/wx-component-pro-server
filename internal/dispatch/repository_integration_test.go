//go:build integration

package dispatch_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	_ "github.com/go-sql-driver/mysql"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

// 本文件专盯 Repository 的「先查后写」与撞唯一键转 UPDATE —— 两者都是数据库行为，
// 内存 fake 证明不了。尤其那条「UPDATE 分支不碰 secret_enc」：它是
// 「首次创建才返回明文密钥」这条语义的落点，写错就会把密钥悄悄换掉。
//
// 跑法：
//
//	WXC_TEST_DSN='user:pass@tcp(127.0.0.1:3306)/wxcp_test?parseTime=true&charset=utf8mb4&loc=Local' \
//	  go test -tags integration ./internal/dispatch/
//
// 目标库要先跑过 sqls/develop/develop.sql。**不要指向生产库**。

const testDSNEnv = "WXC_TEST_DSN"

const repoAppID = "wxdispatchitest01"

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

// newIntegrationRepo 建一个真连库的仓储，并清掉本用例的测试行。
// 取号起点抬到当前 MAX(id)+1：local 计数器每次从 0 开始，不抬就会撞主键。
func newIntegrationRepo(t *testing.T, db *sql.DB) *dispatch.Repository {
	t.Helper()

	clean := func() {
		if _, err := db.Exec(
			`DELETE FROM authorizer_endpoint WHERE authorizer_appid = ?`, repoAppID); err != nil {
			t.Fatalf("清理测试行失败: %v", err)
		}
	}
	clean()
	t.Cleanup(clean)

	var maxID int64
	if err := db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM authorizer_endpoint`).Scan(&maxID); err != nil {
		t.Fatalf("读 MAX(id) 失败: %v", err)
	}
	return dispatch.NewRepository(db, idgen.New(cache.NewLocal(), maxID+1, 1))
}

// 无行时 Get 返回 ErrNoEndpoint，而不是零值行或 sql.ErrNoRows。
func TestRepositoryGetOnMissingRow(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db)

	if _, err := repo.Get(context.Background(), repoAppID); !errors.Is(err, dispatch.ErrNoEndpoint) {
		t.Fatalf("Get() err = %v, want ErrNoEndpoint", err)
	}
}

// 先查后写：第一次 Save 走 INSERT（created=true 且取了号），
// 第二次走 UPDATE（created=false、不取号、**不碰 secret_enc**）。
func TestRepositorySaveInsertThenUpdate(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db)
	ctx := context.Background()

	first := &dispatch.Row{
		AuthorizerAppID: repoAppID,
		URL:             "https://a.example/wx",
		SecretEnc:       "enc-first",
		PublicOnly:      true,
		Enabled:         true,
	}
	created, err := repo.Save(ctx, first, false)
	if err != nil {
		t.Fatalf("首次 Save() error = %v", err)
	}
	if !created {
		t.Fatal("created = false, want true")
	}
	if first.ID == 0 {
		t.Fatal("Row.ID 没被回填")
	}

	persisted, err := repo.Get(ctx, repoAppID)
	if err != nil || !persisted.PublicOnly {
		t.Fatalf("inserted public policy %+v, %v", persisted, err)
	}

	second := &dispatch.Row{
		AuthorizerAppID: repoAppID,
		URL:             "https://b.example/wx",
		// 调用方每次都会带一个新生成的候选密钥进来 —— UPDATE 分支必须忽略它，
		// 否则「改个地址」会把下游手里的密钥悄悄换掉。
		SecretEnc: "enc-candidate-should-be-ignored",
		Enabled:   false,
	}
	created, err = repo.Save(ctx, second, true)
	if err != nil {
		t.Fatalf("再次 Save() error = %v", err)
	}
	if created {
		t.Fatal("created = true, want false（第二次是更新）")
	}
	if second.ID != first.ID {
		t.Fatalf("Row.ID = %d, want 原行 id %d（不该取新号）", second.ID, first.ID)
	}

	got, err := repo.Get(ctx, repoAppID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.URL != "https://b.example/wx" || got.Enabled || got.PublicOnly {
		t.Fatalf("url/enabled = %q/%v, want b.example/false", got.URL, got.Enabled)
	}
	if got.SecretEnc != "enc-first" {
		t.Fatalf("secret_enc = %q, want 保持 enc-first（UPDATE 不该碰它）", got.SecretEnc)
	}

	var n int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM authorizer_endpoint WHERE authorizer_appid = ?`, repoAppID).Scan(&n); err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("行数 = %d, want 1（唯一键钉住每个 appid 一行）", n)
	}
}

// 撞唯一键回查转 UPDATE。
//
// 用并发而不是「手工先插一行再 Save」：后者会被 Save 自己的查重挡在 UPDATE 分支，
// 根本走不到撞键那条路。N 个 goroutine 同时给一个**全新** appid 保存配置时，
// 它们会同时判定「不存在」，只有一个能 INSERT 成功，其余撞
// uk_authorizer_endpoint_appid 后回查转 UPDATE。
//
// 断言两件事：created=true 恰好一个（否则会有人拿到一个没落库的明文密钥），
// 且库里只有一行（否则唯一键或回查逻辑没生效）。
func TestRepositorySaveRecoversFromDuplicateKey(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db)
	ctx := context.Background()

	const racers = 8
	createdFlags := make([]bool, racers)
	errs := make([]error, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			createdFlags[i], errs[i] = repo.Save(ctx, &dispatch.Row{
				AuthorizerAppID: repoAppID,
				URL:             "https://downstream.example/wx",
				SecretEnc:       fmt.Sprintf("enc-candidate-%d", i),
				Enabled:         true,
			}, false)
		}(i)
	}
	close(start)
	wg.Wait()

	var created int
	for i := range createdFlags {
		if errs[i] != nil {
			t.Fatalf("第 %d 个并发 Save error = %v", i, errs[i])
		}
		if createdFlags[i] {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created=true 的数量 = %d, want 恰好 1（多于 1 意味着有人拿到了没落库的密钥）", created)
	}

	var n int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM authorizer_endpoint WHERE authorizer_appid = ?`, repoAppID).Scan(&n); err != nil {
		t.Fatalf("统计行数失败: %v", err)
	}
	if n != 1 {
		t.Fatalf("行数 = %d, want 1", n)
	}
}

// SaveSecret 只改密钥列，不动地址与启用状态。
func TestRepositorySaveSecretOnlyTouchesSecret(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db)
	ctx := context.Background()

	row := &dispatch.Row{
		AuthorizerAppID: repoAppID,
		URL:             "https://a.example/wx",
		SecretEnc:       "enc-old",
		Enabled:         false,
	}
	if _, err := repo.Save(ctx, row, false); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if err := repo.SaveSecret(ctx, repoAppID, "enc-new"); err != nil {
		t.Fatalf("SaveSecret() error = %v", err)
	}

	got, err := repo.Get(ctx, repoAppID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.SecretEnc != "enc-new" {
		t.Fatalf("secret_enc = %q, want enc-new", got.SecretEnc)
	}
	if got.URL != "https://a.example/wx" || got.Enabled {
		t.Fatalf("重置密钥动了 url/enabled: %q/%v", got.URL, got.Enabled)
	}
}

// 无行时 SaveSecret / Delete 返回 ErrNoEndpoint —— 让调用方能把
// 「本来就没有」和「删掉了」区分开，而不是一律回成功。
func TestRepositorySaveSecretAndDeleteOnMissingRow(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db)
	ctx := context.Background()

	if err := repo.SaveSecret(ctx, repoAppID, "enc-x"); !errors.Is(err, dispatch.ErrNoEndpoint) {
		t.Fatalf("SaveSecret err = %v, want ErrNoEndpoint", err)
	}
	if err := repo.Delete(ctx, repoAppID); !errors.Is(err, dispatch.ErrNoEndpoint) {
		t.Fatalf("Delete err = %v, want ErrNoEndpoint", err)
	}
}

func TestRepositoryDelete(t *testing.T) {
	db := openTestDB(t)
	repo := newIntegrationRepo(t, db)
	ctx := context.Background()

	row := &dispatch.Row{
		AuthorizerAppID: repoAppID,
		URL:             "https://a.example/wx",
		SecretEnc:       "enc-old",
		Enabled:         true,
	}
	if _, err := repo.Save(ctx, row, false); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	if err := repo.Delete(ctx, repoAppID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := repo.Get(ctx, repoAppID); !errors.Is(err, dispatch.ErrNoEndpoint) {
		t.Fatalf("Get err = %v, want ErrNoEndpoint", err)
	}
}

func TestPlatformTogglePreservesTenantDestinationPolicy(t *testing.T) {
	box, err := secretbox.New(testMasterKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	svc := dispatch.NewService(newIntegrationRepo(t, openTestDB(t)), box)
	for i, step := range []struct {
		save                func(context.Context, string, string, bool) (*dispatch.SaveResult, error)
		url                 string
		enabled, wantPublic bool
	}{
		{svc.SavePublic, "https://notify.example/Hook", true, true},
		{svc.Save, "https://notify.example/Hook", false, true},
		{svc.Save, "https://notify.example/new?next=1", true, true},
		{svc.SaveAllowPrivate, "http://10.0.0.1/Hook", true, false},
		{svc.SavePublic, "https://notify.example/Hook", true, true},
		{svc.Save, "https://other.example/hook", true, true},
	} {
		res, err := step.save(ctx, repoAppID, step.url, step.enabled)
		if err != nil {
			t.Fatal(err)
		}
		got, err := svc.Get(ctx, repoAppID)
		if err != nil {
			t.Fatal(err)
		}
		if got.PublicOnly != step.wantPublic || res.Endpoint.PublicOnly != step.wantPublic || got.Enabled != step.enabled || got.URL != step.url || res.Created != (i == 0) {
			t.Fatalf("step %d: persisted public_only=%t, returned=%t; want %t, enabled %t, url %q", i, got.PublicOnly, res.Endpoint.PublicOnly, step.wantPublic, step.enabled, step.url)
		}
	}
}
