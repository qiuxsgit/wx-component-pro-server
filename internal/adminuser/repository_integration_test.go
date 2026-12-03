//go:build integration

package adminuser_test

import (
	"context"
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

// 两名已通过鉴权的管理员同时停用对方，只有先取得锁的一方能提交。
func TestConcurrentDisableKeepsLastAdmin(t *testing.T) {
	db := testdb.Open(t)
	var active int
	if err := db.QueryRow("SELECT COUNT(*) FROM admin_user WHERE status=1").Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 0 {
		t.Skip("最后一个账号测试需要没有现存 active 管理员的测试库")
	}
	ctx := context.Background()
	users := adminuser.NewRepository(db, testdb.IDGen(t, db, "admin_user"))
	ids := make([]int64, 2)
	for i, name := range []string{"p5-concurrent-a", "p5-concurrent-b"} {
		user, err := users.Create(ctx, name, "unused")
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = user.ID
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", user.ID) })
	}
	start := make(chan struct{})
	done := make(chan error, 2)
	for i := range ids {
		go func() {
			<-start
			disabled := 0
			_, err := users.Update(ctx, ids[i], ids[1-i], &disabled, "")
			done <- err
		}()
	}
	close(start)
	first, second := <-done, <-done
	if !(first == nil && errors.Is(second, adminuser.ErrCannotDisable) || second == nil && errors.Is(first, adminuser.ErrCannotDisable)) {
		t.Fatalf("disable errors: %v, %v", first, second)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM admin_user WHERE status=1").Scan(&active); err != nil || active != 1 {
		t.Fatalf("active=%d err=%v", active, err)
	}
}
