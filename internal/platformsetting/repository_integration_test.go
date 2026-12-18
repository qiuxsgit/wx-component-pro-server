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

func TestToAPIsCallbackSetting(t *testing.T) {
	db := testdb.Open(t)
	repo := platformsetting.NewRepository(db, nil)
	ctx := t.Context()
	const key = "toapis_callback_url"
	var original, remark string
	if err := db.QueryRow("SELECT config_value,remark FROM system_config WHERE config_key=?", key).Scan(&original, &remark); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testdb.Exec(t, db, "UPDATE system_config SET config_value=?,remark=? WHERE config_key=?", original, remark, key)
	})
	origin, err := repo.PlatformBaseURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"https://open.example.com/callback/toapis", "https://new.example.com/hooks/image", ""} {
		if _, err := repo.UpdateSetting(ctx, key, &value, remark); err != nil {
			t.Fatal(err)
		}
		want := value
		if value == "" {
			want = platformsetting.ToAPIsCallbackURL(origin, true)
		}
		if got, err := repo.ToAPIsCallback(ctx, true); err != nil || got != want {
			t.Fatalf("callback = %q, %v, want %q", got, err, want)
		}
		if got, err := repo.ToAPIsCallback(ctx, false); err != nil || got != "" {
			t.Fatalf("callback without signing key = %q, %v", got, err)
		}
	}
}
