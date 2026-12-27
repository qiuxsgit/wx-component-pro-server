//go:build integration

package tenant_test

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

// 清理只处理本包测试使用的租户和手机号前缀。
const (
	namePrefix  = "itest-tenant-"
	phonePrefix = "1990001"
)

type env struct {
	db       *sql.DB
	tenants  *tenant.Repository
	accounts *account.Repository
}

func newEnv(t *testing.T) env {
	t.Helper()
	db := testdb.Open(t)
	clean := func() {
		const sub = `(SELECT id FROM tenant WHERE name LIKE ?)`
		for _, table := range []string{"member_authorizer", "tenant_invitation", "template_project_tenant", "operation_log", "tenant_role_permission"} {
			testdb.Exec(t, db, `DELETE FROM `+table+` WHERE tenant_id IN `+sub, namePrefix+"%")
		}
		testdb.Exec(t, db, `DELETE FROM tenant_member WHERE tenant_id IN `+sub, namePrefix+"%")
		testdb.Exec(t, db, `DELETE FROM tenant WHERE name LIKE ?`, namePrefix+"%")
		testdb.Exec(t, db, `DELETE FROM account WHERE phone LIKE ?`, phonePrefix+"%")
	}
	clean()
	t.Cleanup(clean)
	ids := testdb.IDGen(t, db, "tenant", "tenant_member", "tenant_role_permission", "account", "tenant_invitation", "member_authorizer")
	return env{db: db, tenants: tenant.NewRepository(db, ids), accounts: account.NewRepository(db, ids)}
}

func (e env) newAccount(t *testing.T, suffix string) *account.Account {
	t.Helper()
	a, err := e.accounts.Create(context.Background(), phonePrefix+suffix, "", "")
	if err != nil {
		t.Fatalf("造账号失败: %v", err)
	}
	return a
}

func intPtr(n int) *int { return &n }

func TestCreateSelfServiceWritesOwnerAndDefaults(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.newAccount(t, "0001")

	tn, err := e.tenants.Create(ctx, tenant.CreateParams{
		Name: namePrefix + "a", OwnerAccountID: owner.ID, SelfServiceQuota: intPtr(1),
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if tn.Status != tenant.StatusActive || tn.CreatorAccountID == nil || *tn.CreatorAccountID != owner.ID {
		t.Fatalf("Create() = %+v", tn)
	}

	m, err := e.tenants.GetMember(ctx, tn.ID, owner.ID)
	if err != nil || m.Role != tenantperm.RoleOwner || m.Phone != owner.Phone {
		t.Fatalf("owner 成员行 = %+v, %v", m, err)
	}

	for _, role := range []tenantperm.Role{tenantperm.RoleAdmin, tenantperm.RoleUser} {
		got, err := e.tenants.RolePermissions(ctx, tn.ID, role)
		if err != nil {
			t.Fatal(err)
		}
		if want := tenantperm.Defaults(role); !reflect.DeepEqual(got, want) {
			t.Errorf("%s 权限 = %v, want 默认值 %v", role, got, want)
		}
	}
}

func TestWorkspaceIdentifierAndRemark(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.newAccount(t, "0301")
	p := tenant.CreateParams{Name: namePrefix + "identifier", Identifier: " Team_1-ops ", Remark: "  账号运营  ", OwnerAccountID: owner.ID}
	row, err := e.tenants.Create(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if row.Identifier != "Team_1-ops" || row.Remark != "账号运营" {
		t.Fatalf("created: %+v", row)
	}
	if err := e.tenants.UpdateName(ctx, row.ID, namePrefix+"renamed"); err != nil {
		t.Fatal(err)
	}
	saved, err := e.tenants.Get(ctx, row.ID)
	if err != nil || saved.Identifier != row.Identifier || saved.Remark != row.Remark {
		t.Fatalf("after rename: %+v, %v", saved, err)
	}
	p.Identifier = "无效标识"
	if _, err := e.tenants.Create(ctx, p); !errors.Is(err, tenant.ErrInvalidIdentifier) {
		t.Fatalf("invalid identifier: %v", err)
	}
	p.Identifier, p.Remark = "", strings.Repeat("长", 501)
	if _, err := e.tenants.Create(ctx, p); !errors.Is(err, tenant.ErrInvalidRemark) {
		t.Fatalf("invalid remark: %v", err)
	}
	p.Remark = ""
	generated, err := e.tenants.Create(ctx, p)
	if err != nil || !strings.HasPrefix(generated.Identifier, "ws-") {
		t.Fatalf("generated identifier: %+v, %v", generated, err)
	}
}

func TestConcurrentWorkspaceIdentifierConflict(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	accounts := []*account.Account{e.newAccount(t, "0302"), e.newAccount(t, "0303")}
	results := make(chan error, len(accounts))
	for _, owner := range accounts {
		go func() {
			_, err := e.tenants.Create(ctx, tenant.CreateParams{
				Name: namePrefix + "conflict", Identifier: "integration-unique", OwnerAccountID: owner.ID, SelfServiceQuota: intPtr(1),
			})
			results <- err
		}()
	}
	winner, loser := <-results, <-results
	if winner != nil {
		winner, loser = loser, winner
	}
	if winner != nil || !errors.Is(loser, tenant.ErrIdentifierTaken) {
		t.Fatalf("concurrent creates: %v, %v", winner, loser)
	}
}

func TestCreateQuota(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.newAccount(t, "0002")
	self := func(name string, quota int) error {
		_, err := e.tenants.Create(ctx, tenant.CreateParams{
			Name: namePrefix + name, OwnerAccountID: owner.ID, SelfServiceQuota: intPtr(quota),
		})
		return err
	}

	if err := self("q1", 1); err != nil {
		t.Fatalf("第一个 err = %v", err)
	}
	if err := self("q2", 1); !errors.Is(err, tenant.ErrQuotaExceeded) {
		t.Fatalf("超额 err = %v, want ErrQuotaExceeded", err)
	}
	if err := self("q0", 0); !errors.Is(err, tenant.ErrQuotaExceeded) {
		t.Fatalf("额度 0 err = %v, want ErrQuotaExceeded", err)
	}

	// 平台代建不校验也不占额度。
	byPlatform, err := e.tenants.Create(ctx, tenant.CreateParams{Name: namePrefix + "p", OwnerAccountID: owner.ID})
	if err != nil || byPlatform.CreatorAccountID != nil {
		t.Fatalf("平台代建 = %+v, %v", byPlatform, err)
	}
	if err := self("q3", 2); err != nil {
		t.Fatalf("额度 2 时第二个 err = %v（平台代建的不该占额度）", err)
	}
}

// 并发自助创建：account 行上的 FOR UPDATE 把「数一数 + 插入」串行化，额度 1 只能成功一个。
func TestCreateQuotaConcurrent(t *testing.T) {
	e := newEnv(t)
	owner := e.newAccount(t, "0003")

	var wg sync.WaitGroup
	results := make([]error, 5)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = e.tenants.Create(context.Background(), tenant.CreateParams{
				Name: namePrefix + "c", OwnerAccountID: owner.ID, SelfServiceQuota: intPtr(1),
			})
		}(i)
	}
	wg.Wait()

	ok := 0
	for _, err := range results {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, tenant.ErrQuotaExceeded):
			t.Fatalf("非预期错误: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("成功 %d 个, want 1", ok)
	}
}

func TestCreateQuotaConcurrentAcrossAccounts(t *testing.T) {
	e := newEnv(t)
	suffixes := []string{"0101", "0102", "0103", "0104", "0105", "0106", "0107", "0108"}
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]error, len(suffixes))
	for i, suffix := range suffixes {
		owner := e.newAccount(t, suffix)
		wg.Go(func() {
			<-start
			_, results[i] = e.tenants.Create(context.Background(), tenant.CreateParams{
				Name: namePrefix + "independent", OwnerAccountID: owner.ID, SelfServiceQuota: intPtr(1),
			})
		})
	}
	close(start)
	wg.Wait()
	for _, err := range results {
		if err != nil {
			t.Errorf("不同账号各建一个租户: %v", err)
		}
	}
}

func TestMembersAndMemberships(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	alice := e.newAccount(t, "0011")
	bob := e.newAccount(t, "0012")

	t1, err := e.tenants.Create(ctx, tenant.CreateParams{Name: namePrefix + "m1", OwnerAccountID: alice.ID})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := e.tenants.Create(ctx, tenant.CreateParams{Name: namePrefix + "m2", OwnerAccountID: bob.ID})
	if err != nil {
		t.Fatal(err)
	}
	// P3 才有加成员的仓储方法，这里直接写一行：alice 是 t2 的 user。
	joinedAt := t2.CreatedAt.Add(time.Microsecond)
	testdb.Exec(t, e.db, `INSERT INTO tenant_member (id, tenant_id, account_id, role, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`, -t2.ID, t2.ID, alice.ID, tenantperm.RoleUser, joinedAt, joinedAt)

	ms, err := e.tenants.ListMemberships(ctx, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].Tenant.ID != t1.ID || ms[0].Role != tenantperm.RoleOwner ||
		ms[1].Tenant.ID != t2.ID || ms[1].Role != tenantperm.RoleUser {
		t.Fatalf("ListMemberships() = %+v", ms)
	}

	members, err := e.tenants.ListMembers(ctx, t2.ID)
	if err != nil {
		t.Fatal(err)
	}
	// owner 排第一，其余按加入时间。
	if len(members) != 2 || members[0].AccountID != bob.ID || members[1].AccountID != alice.ID {
		t.Fatalf("ListMembers() = %+v", members)
	}

	if _, err := e.tenants.GetMember(ctx, t1.ID, bob.ID); !errors.Is(err, tenant.ErrNotMember) {
		t.Fatalf("GetMember(非成员) err = %v, want ErrNotMember", err)
	}
}

func TestReplaceRolePermissions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.newAccount(t, "0021")
	tn, err := e.tenants.Create(ctx, tenant.CreateParams{Name: namePrefix + "r", OwnerAccountID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	want := []tenantperm.Key{tenantperm.MPCodeCommit, tenantperm.MPRelease}
	if err := e.tenants.ReplaceRolePermissions(ctx, tn.ID, tenantperm.RoleUser, want); err != nil {
		t.Fatalf("ReplaceRolePermissions() error = %v", err)
	}
	testdb.Exec(t, e.db, `INSERT INTO tenant_role_permission(id,tenant_id,role,permission_key,created_at,updated_at)
		VALUES (-2210021,?,?,'callback.view',NOW(6),NOW(6)), (-2210022,?,?,'callback.replay',NOW(6),NOW(6))`,
		tn.ID, tenantperm.RoleUser, tn.ID, tenantperm.RoleUser)
	got, err := e.tenants.RolePermissions(ctx, tn.ID, tenantperm.RoleUser)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("RolePermissions() = %v, %v, want %v", got, err, want)
	}
	// 只动 user，admin 保持默认。
	defaults := tenantperm.Defaults(tenantperm.RoleAdmin)
	if adm, err := e.tenants.RolePermissions(ctx, tn.ID, tenantperm.RoleAdmin); err != nil || !reflect.DeepEqual(adm, defaults) {
		t.Errorf("admin 权限被波及：got %v, %v, want %v", adm, err, defaults)
	}

	if ok, err := e.tenants.HasPermission(ctx, tn.ID, tenantperm.RoleUser, tenantperm.MPRelease); err != nil || !ok {
		t.Errorf("HasPermission(mp.release) = %v, %v, want true", ok, err)
	}
	if ok, _ := e.tenants.HasPermission(ctx, tn.ID, tenantperm.RoleUser, tenantperm.MPAudit); ok {
		t.Error("HasPermission(mp.audit) = true，已被收回")
	}

	// 空清单 = 收回全部。
	if err := e.tenants.ReplaceRolePermissions(ctx, tn.ID, tenantperm.RoleUser, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.tenants.RolePermissions(ctx, tn.ID, tenantperm.RoleUser); len(got) != 0 {
		t.Errorf("收回后 = %v, want 空", got)
	}

	// owner 不落行，拒绝写。
	if err := e.tenants.ReplaceRolePermissions(ctx, tn.ID, tenantperm.RoleOwner, nil); !errors.Is(err, tenantperm.ErrRoleNotConfigurable) {
		t.Errorf("owner err = %v, want ErrRoleNotConfigurable", err)
	}
}

func TestReplaceRolePermissionsConcurrent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.newAccount(t, "0022")
	tn, err := e.tenants.Create(ctx, tenant.CreateParams{Name: namePrefix + "replace", OwnerAccountID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.tenants.ReplaceRolePermissions(ctx, tn.ID, tenantperm.RoleUser, nil); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	start := make(chan struct{})
	requests := [][]tenantperm.Key{
		{tenantperm.MPCodeCommit, tenantperm.MPAudit},
		{tenantperm.MPCodeCommit, tenantperm.MPRelease},
		{tenantperm.DispatchManage, tenantperm.TokenRefresh},
		{tenantperm.MPAudit, tenantperm.TokenRefresh},
	}
	results := make([]error, len(requests))
	for i, keys := range requests {
		wg.Go(func() {
			<-start
			results[i] = e.tenants.ReplaceRolePermissions(ctx, tn.ID, tenantperm.RoleUser, keys)
		})
	}
	close(start)
	wg.Wait()
	for _, err := range results {
		if err != nil {
			t.Errorf("并发覆盖权限: %v", err)
		}
	}

	got, err := e.tenants.RolePermissions(ctx, tn.ID, tenantperm.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	for _, keys := range requests {
		if reflect.DeepEqual(got, keys) {
			return
		}
	}
	t.Errorf("最终权限 %v 与所有提交的完整清单均不一致", got)
}

func TestRetiredMPPermissionsAreIgnored(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.newAccount(t, "0023")
	tn, err := e.tenants.Create(ctx, tenant.CreateParams{Name: namePrefix + "retired", OwnerAccountID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	ids := testdb.IDGen(t, e.db, "tenant_role_permission")
	for _, key := range []tenantperm.Key{tenantperm.MPDomain, tenantperm.MPPrivacy} {
		id, err := ids.Next(ctx, "tenant_role_permission")
		if err != nil {
			t.Fatal(err)
		}
		testdb.Exec(t, e.db, `INSERT INTO tenant_role_permission
			(id, tenant_id, role, permission_key, created_at, updated_at) VALUES (?, ?, ?, ?, NOW(6), NOW(6))`,
			id, tn.ID, tenantperm.RoleUser, key)
		has, err := e.tenants.HasPermission(ctx, tn.ID, tenantperm.RoleUser, key)
		if err != nil || has {
			t.Fatalf("retired %s granted: %v, %v", key, has, err)
		}
	}
	got, err := e.tenants.RolePermissions(ctx, tn.ID, tenantperm.RoleUser)
	if err != nil || !reflect.DeepEqual(got, tenantperm.Defaults(tenantperm.RoleUser)) {
		t.Fatalf("role permissions = %v, %v", got, err)
	}
}

func TestDeletedTenantIsInvisible(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.newAccount(t, "0031")
	tn, err := e.tenants.Create(ctx, tenant.CreateParams{
		Name: namePrefix + "d", OwnerAccountID: owner.ID, SelfServiceQuota: intPtr(1),
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := e.tenants.UpdateName(ctx, tn.ID, "  "+namePrefix+"d2 "); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.tenants.Get(ctx, tn.ID); got.Name != namePrefix+"d2" {
		t.Errorf("改名后 = %q", got.Name)
	}
	if err := e.tenants.UpdateName(ctx, tn.ID, ""); !errors.Is(err, tenant.ErrInvalidName) {
		t.Errorf("空名 err = %v, want ErrInvalidName", err)
	}

	if err := e.tenants.Delete(ctx, tn.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tenants.Get(ctx, tn.ID); !errors.Is(err, tenant.ErrNotFound) {
		t.Errorf("注销后 Get err = %v, want ErrNotFound", err)
	}
	if ms, _ := e.tenants.ListMemberships(ctx, owner.ID); len(ms) != 0 {
		t.Errorf("注销后仍出现在 ListMemberships：%+v", ms)
	}
	// 注销的不占额度。
	if _, err := e.tenants.Create(ctx, tenant.CreateParams{
		Name: namePrefix + "d3", OwnerAccountID: owner.ID, SelfServiceQuota: intPtr(1),
	}); err != nil {
		t.Errorf("注销后再建 err = %v", err)
	}
}

func TestDeletedTenantCannotBeReactivated(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := e.newAccount(t, "0032")
	tn, err := e.tenants.Create(ctx, tenant.CreateParams{Name: namePrefix + "deleted", OwnerAccountID: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.tenants.Delete(ctx, tn.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.tenants.SetStatus(ctx, tn.ID, tenant.StatusActive); !errors.Is(err, tenant.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := e.tenants.Get(ctx, tn.ID); !errors.Is(err, tenant.ErrNotFound) {
		t.Errorf("试图启用已注销租户后 Get() err = %v, want ErrNotFound", err)
	}
}
