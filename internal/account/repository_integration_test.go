//go:build integration

package account_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

// 测试数据统一用 1990000 开头的手机号，清理按这个前缀删。
const phonePrefix = "1990000"

func newRepo(t *testing.T) *account.Repository {
	t.Helper()
	db := testdb.Open(t)
	clean := func() { testdb.Exec(t, db, `DELETE FROM account WHERE phone LIKE ?`, phonePrefix+"%") }
	clean()
	t.Cleanup(clean)
	return account.NewRepository(db, testdb.IDGen(t, db, "account"))
}

func TestCreateAndGet(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()

	a, err := repo.Create(ctx, phonePrefix+"0001", "", "李小满")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if a.ID == 0 || a.Status != account.StatusActive || a.HasPassword() {
		t.Fatalf("Create() = %+v", a)
	}
	if _, err := repo.Create(ctx, phonePrefix+"0001", "", ""); !errors.Is(err, account.ErrPhoneExists) {
		t.Fatalf("重复 Create err = %v, want ErrPhoneExists", err)
	}

	byPhone, err := repo.GetByPhone(ctx, phonePrefix+"0001")
	if err != nil || byPhone.ID != a.ID || byPhone.Nickname != "李小满" {
		t.Fatalf("GetByPhone() = %+v, %v", byPhone, err)
	}
	if _, err := repo.GetByID(ctx, -999); !errors.Is(err, account.ErrNotFound) {
		t.Fatalf("GetByID(不存在) err = %v, want ErrNotFound", err)
	}
}

func TestGetOrCreateByPhoneConcurrent(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	phone := phonePrefix + "0002"

	// 两个并发的首次登录：一个新建，另一个撞唯一键后回查，拿到同一个账号。
	var wg sync.WaitGroup
	ids := make([]int64, 2)
	created := make([]bool, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			a, c, err := repo.GetOrCreateByPhone(ctx, phone)
			errs[i], created[i] = err, c
			if a != nil {
				ids[i] = a.ID
			}
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 个 GetOrCreateByPhone() error = %v", i, err)
		}
	}
	if ids[0] != ids[1] {
		t.Fatalf("两次拿到的账号不同：%d vs %d", ids[0], ids[1])
	}
	if created[0] == created[1] {
		t.Fatalf("created = %v，应恰好一个为 true", created)
	}
}

func TestUpdates(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	a, err := repo.Create(ctx, phonePrefix+"0003", "", "")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	quota := 5
	if err := repo.UpdatePassword(ctx, a, "$2a$12$hash"); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateNickname(ctx, a.ID, "李小满"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.SetStatus(ctx, a.ID, account.StatusDisabled); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetTenantQuota(ctx, a.ID, &quota); err != nil {
		t.Fatal(err)
	}
	if err := repo.TouchLogin(ctx, a.ID, "203.0.113.1"); err != nil {
		t.Fatal(err)
	}

	got, err := repo.GetByID(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.HasPassword() || got.Nickname != "李小满" || got.Status != account.StatusDisabled || got.TenantQuota == nil ||
		*got.TenantQuota != 5 || got.LastLoginIP != "203.0.113.1" || got.LastLoginAt == nil {
		t.Fatalf("更新后 = %+v", got)
	}

	// 额度置回 nil：回到全局值。
	if err := repo.SetTenantQuota(ctx, a.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.GetByID(ctx, a.ID); got.TenantQuota != nil {
		t.Fatalf("TenantQuota = %v, want nil", *got.TenantQuota)
	}
}

func TestUpdatePhoneRejectsOccupiedNumberAndStaleSnapshot(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	current, err := repo.Create(ctx, phonePrefix+"0004", "hash", "昵称")
	if err != nil {
		t.Fatal(err)
	}
	occupied, err := repo.Create(ctx, phonePrefix+"0005", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdatePhone(ctx, current, occupied.Phone); !errors.Is(err, account.ErrPhoneExists) {
		t.Fatalf("occupied phone = %v", err)
	}
	var wg sync.WaitGroup
	var errorsByRequest [2]error
	for i, number := range []string{phonePrefix + "0006", phonePrefix + "0007"} {
		wg.Go(func() { errorsByRequest[i] = repo.UpdatePhone(ctx, current, number) })
	}
	wg.Wait()
	if !(errorsByRequest[0] == nil && errors.Is(errorsByRequest[1], account.ErrCredentialChanged) ||
		errorsByRequest[1] == nil && errors.Is(errorsByRequest[0], account.ErrCredentialChanged)) {
		t.Fatalf("concurrent updates = %v", errorsByRequest)
	}
	got, err := repo.GetByID(ctx, current.ID)
	if err != nil || got.Phone == current.Phone || got.Phone == occupied.Phone || got.SessionVersion != current.SessionVersion+1 ||
		got.Nickname != current.Nickname || got.PasswordHash != current.PasswordHash {
		t.Fatalf("updated account = %+v, %v", got, err)
	}
}

func TestList(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	for _, suffix := range []string{"0011", "0012", "0013"} {
		if _, err := repo.Create(ctx, phonePrefix+suffix, "", ""); err != nil {
			t.Fatal(err)
		}
	}

	list, total, err := repo.List(ctx, account.ListFilter{PhonePrefix: phonePrefix + "001", Limit: 2})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if total != 3 || len(list) != 2 {
		t.Fatalf("List() total = %d, len = %d, want 3 / 2", total, len(list))
	}
	// 新建的排前面。
	if list[0].Phone != phonePrefix+"0013" {
		t.Errorf("list[0] = %s, want 最新建的 %s", list[0].Phone, phonePrefix+"0013")
	}
}
