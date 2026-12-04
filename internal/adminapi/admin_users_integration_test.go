//go:build integration

package adminapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

// 注入单次批量删除故障，其他 Redis 操作照常执行。
type cleanupCache struct {
	cache.Cache
	failedIndex string
	afterIssue  func()
}

func (c *cleanupCache) SetIndexed(ctx context.Context, key, index, value string, ttl time.Duration) error {
	err := c.Cache.SetIndexed(ctx, key, index, value, ttl)
	if err == nil && c.afterIssue != nil {
		c.afterIssue()
	}
	return err
}

func (c *cleanupCache) DelIndex(_ context.Context, key string) error {
	c.failedIndex = key
	return errors.New("test: Redis cleanup unavailable")
}

func TestPlatformAdminUsers(t *testing.T) {
	db := testdb.Open(t)
	redisAddr := os.Getenv("WXC_TEST_REDIS_ADDR")
	if redisAddr == "" {
		t.Skip("需要 WXC_TEST_REDIS_ADDR")
	}
	ctx := context.Background()
	mc := &cleanupCache{Cache: cache.NewRedis(redisAddr, "", 0)}
	prefix := fmt.Sprintf("test:p5:%d:", time.Now().UnixNano())
	store := adminsession.NewStore(mc, prefix, time.Minute)
	users := adminuser.NewRepository(db, testdb.IDGen(t, db, "admin_user"))
	const ownerName = "p5-admin-test-owner"
	const otherName = "1:0" // 历史用户名可以长得和新格式存值一样。
	hash, err := adminuser.HashPassword("testpassword")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := users.Create(ctx, ownerName, hash)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", owner.ID) })
	testdb.Exec(t, db, "UPDATE admin_user SET role='owner' WHERE id=?", owner.ID)
	r := gin.New()
	audit := oplog.NewRepository(db, testdb.IDGen(t, db, "operation_log"))
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM operation_log WHERE actor_type=1 AND actor_id=? AND actor_name=?", owner.ID, ownerName)
	})
	api := adminapi.New(adminapi.Deps{Users: users, Oplog: audit, Registry: &fakeRegistry{initialized: true}, AdminSession: store, MC: mc, Logger: slog.Default()})
	api.Register(r.Group("/api/admin/v1"))
	const base = "/api/admin/v1"
	login := func(name, password string) *http.Cookie {
		t.Helper()
		w := do(r, "POST", base+"/auth/login", fmt.Sprintf(`{"username":%q,"password":%q}`, name, password))
		e := decode(t, w)
		var identity struct{ Role string }
		want := "admin"
		if name == ownerName {
			want = "owner"
		}
		if err := json.Unmarshal(e.Data, &identity); e.Code != 200 || err != nil || identity.Role != want {
			t.Fatalf("login %s role = %q, want %q, code=%d err=%v", name, identity.Role, want, e.Code, err)
		}
		return findCookie(t, w, adminsession.CookieAdmin)
	}
	ownerCookie := login(ownerName, "testpassword")
	request := func(cookie *http.Cookie, method, path, body string, want int) envelope {
		t.Helper()
		w := doWithCookie(r, method, base+path, body, cookie)
		e := decode(t, w)
		if w.Code != 200 || (want < 1000 && e.Code != want) || (want >= 1000 && e.SubCode != want) {
			t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
		}
		if path == "/auth/me" {
			t.Logf("%s %s => %s", method, base+path, w.Body)
		}
		return e
	}
	// 登录页会 trim。输入先去除首尾空白，再按数据库列宽验证。
	padded := strings.Repeat(" ", 64) + otherName + "  "
	newUser := request(ownerCookie, "POST", "/admin-users", fmt.Sprintf(`{"username":%q,"password":"initialpassword","role":"owner"}`, padded), 201)
	var created struct{ ID, Role string }
	if err := json.Unmarshal(newUser.Data, &created); err != nil || created.ID == "" || created.Role != "admin" {
		t.Fatalf("create: %s (%v)", newUser.Data, err)
	}
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", created.ID) })
	request(ownerCookie, "POST", "/admin-users", `{"username":"   ","password":"initialpassword"}`, 400)
	list := request(ownerCookie, "GET", "/admin-users", "", 200)
	if strings.Contains(string(list.Data), "password") || strings.Contains(string(list.Data), "$2") || !strings.Contains(string(list.Data), otherName) {
		t.Fatalf("list: %s", list.Data)
	}
	request(ownerCookie, "PATCH", "/admin-users/"+strconv.FormatInt(owner.ID, 10), `{"status":0}`, 40908)
	old := login(otherName, "initialpassword")
	request(old, "GET", "/admin-users", "", 40301)
	request(old, "POST", "/admin-users", `{"username":"denied","password":"valid-password"}`, 40301)
	request(old, "PATCH", "/admin-users/"+strconv.FormatInt(owner.ID, 10), `{"password":"must-not-change"}`, 40301)
	legacyID, err := store.Create(ctx, otherName)
	if err != nil {
		t.Fatal(err)
	}
	legacy := &http.Cookie{Name: adminsession.CookieAdmin, Value: legacyID}
	for _, c := range []*http.Cookie{old, legacy} {
		if e := request(c, "GET", "/auth/me", "", 200); !strings.Contains(string(e.Data), `"role":"admin"`) || !strings.Contains(string(e.Data), `"username":"1:0"`) {
			t.Fatalf("me: %s", e.Data)
		}
	}
	path := "/admin-users/" + created.ID
	request(ownerCookie, "PATCH", path, `{"status":0}`, 200)
	if mc.failedIndex == "" {
		t.Fatal("没有清理旧会话")
	}
	oldIndex := mc.failedIndex
	e := decode(t, do(r, "POST", base+"/auth/login", `{"username":"1:0","password":"initialpassword"}`))
	assertSub(t, e, 40303)
	request(ownerCookie, "PATCH", path, `{"status":1}`, 200)
	for _, c := range []*http.Cookie{old, legacy} {
		request(c, "GET", "/auth/me", "", 40101)
	}
	beforeReset := login(otherName, "initialpassword")
	if err := mc.Cache.DelIndex(ctx, oldIndex); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := mc.Get(ctx, prefix+old.Value); err != nil || ok {
		t.Fatalf("旧索引没有删除旧会话: ok=%v err=%v", ok, err)
	}
	request(beforeReset, "GET", "/auth/me", "", 200)
	request(ownerCookie, "PATCH", path, `{"password":"newpassword"}`, 200)
	request(beforeReset, "GET", "/auth/me", "", 40101)
	newCookie := login(otherName, "newpassword")
	request(newCookie, "GET", "/auth/me", "", 200)
	request(newCookie, "POST", "/auth/logout", "", 200)
	request(newCookie, "GET", "/auth/me", "", 40101)
	// 请求已按旧密码验证并写入 Redis，在下发 Cookie 之前另一个请求修改密码。
	mc.afterIssue = func() {
		request(ownerCookie, "PATCH", path, `{"password":"changed-in-flight"}`, 200)
	}
	w := do(r, "POST", base+"/auth/login", `{"username":"1:0","password":"newpassword"}`)
	assertSub(t, decode(t, w), 40102)
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("并发改密后仍下发了旧会话 Cookie")
	}
	mc.afterIssue = nil
	request(login(otherName, "changed-in-flight"), "GET", "/auth/me", "", 200)
	ownerPath := "/admin-users/" + strconv.FormatInt(owner.ID, 10)
	request(ownerCookie, "PATCH", ownerPath, `{"password":"new-owner-password"}`, 200)
	request(ownerCookie, "GET", "/auth/me", "", 40101)
	request(login(ownerName, "new-owner-password"), "GET", "/auth/me", "", 200)
	var successes, failures int
	err = db.QueryRow("SELECT SUM(result=1), SUM(result=0 AND error_code=40908) FROM operation_log WHERE actor_type=1 AND actor_id=? AND actor_name=?", owner.ID, ownerName).Scan(&successes, &failures)
	if err != nil || successes != 6 || failures != 1 {
		t.Fatalf("audit successes=%d failures=%d err=%v", successes, failures, err)
	}
}
