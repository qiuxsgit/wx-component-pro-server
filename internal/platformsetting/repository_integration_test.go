//go:build integration

package platformsetting_test

import (
	"context"
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestRepositoryGetUpdate(t *testing.T) {
	db := testdb.Open(t)
	repo := platformsetting.NewRepository(db, nil)
	ctx := context.Background()

	orig, err := repo.Get(ctx)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	t.Cleanup(func() { _ = repo.Update(context.Background(), *orig) })

	if err := repo.Update(ctx, platformsetting.Settings{TenantQuotaDefault: 3, SMSDailyLimit: 42}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	got, err := repo.Get(ctx)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.TenantQuotaDefault != 3 || got.SMSDailyLimit != 42 {
		t.Errorf("Get() = %+v, want 3 / 42", got)
	}

	// 非法值在落库前就被挡下，库里不变。
	if err := repo.Update(ctx, platformsetting.Settings{TenantQuotaDefault: -1, SMSDailyLimit: 42}); !errors.Is(err, platformsetting.ErrInvalid) {
		t.Fatalf("Update(非法) err = %v, want ErrInvalid", err)
	}
	if got, _ := repo.Get(ctx); got.TenantQuotaDefault != 3 {
		t.Errorf("非法 Update 后额度 = %d, want 仍为 3", got.TenantQuotaDefault)
	}
}
