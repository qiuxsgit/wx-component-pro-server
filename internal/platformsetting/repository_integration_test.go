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

func TestWorkstationSettings(t *testing.T) {
	db := testdb.Open(t)
	r := platformsetting.NewRepository(db, nil)
	ctx := t.Context()
	for _, key := range []string{"console_origin", "oa_console_origin", "user_auth_redirect_hosts", "project_mcp_origin", "user_auth_public_origins", "oa_auth_origin"} {
		var original, remark string
		if err := db.QueryRow("SELECT config_value,remark FROM system_config WHERE config_key=?", key).Scan(&original, &remark); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			testdb.Exec(t, db, "UPDATE system_config SET config_value=?,remark=? WHERE config_key=?", original, remark, key)
		})
	}
	save := func(key, value string) {
		t.Helper()
		if _, err := r.UpdateSetting(ctx, key, &value, "test"); err != nil {
			t.Fatal(err)
		}
	}
	save("oa_auth_origin", "")
	save("oa_console_origin", "")
	save("console_origin", "https://console.example.com")
	save("oa_console_origin", "https://oa.example.com")
	save("oa_auth_origin", "https://auth.example.com")
	save("user_auth_public_origins", "https://www.example.com,https://example.com")
	if _, err := r.UpdateConsoleURL(ctx, "https://auth.example.com"); !errors.Is(err, platformsetting.ErrInvalid) {
		t.Fatal("authorization host conflict accepted", err)
	}
	if origins, err := r.PublicOrigins(ctx); err != nil || len(origins) != 2 || origins[1] != "https://example.com" {
		t.Fatal("public origins", origins, err)
	}
	save("project_mcp_origin", "")
	save("user_auth_redirect_hosts", "")
	if s, err := r.PublicSite(ctx); err != nil || s.ConsoleURL != "https://console.example.com" || s.PublicURL != "https://www.example.com" {
		t.Fatal("site did not update", err)
	}
	if _, err := r.UpdateConsoleURL(ctx, "https://bad.other.com"); !errors.Is(err, platformsetting.ErrInvalid) {
		t.Fatal("unrelated site accepted", err)
	}
	if _, err := r.UpdateConsoleURL(ctx, "https://new.example.com"); err != nil {
		t.Fatal(err)
	}
	if s, err := r.ConsoleOrigins(ctx); err != nil || s.Console != "https://new.example.com" || s.OA != "https://oa.example.com" || s.Auth != "https://auth.example.com" {
		t.Fatal("origins did not follow website", err)
	}
	if o, err := r.ProjectMCPOrigin(ctx); err != nil || o != "https://new.example.com" {
		t.Fatal("MCP default", err)
	}
	if hosts, err := r.RedirectHosts(ctx); err != nil || len(hosts) != 1 || hosts[0] != "new.example.com" {
		t.Fatal("hosts default", err)
	}
	save("user_auth_redirect_hosts", "a.example.com,b.example.com")
	save("project_mcp_origin", "https://mcp.example.com")
	if o, err := r.ProjectMCPOrigin(ctx); err != nil || o != "https://mcp.example.com" {
		t.Fatal("MCP override", err)
	}
	if hosts, err := r.RedirectHosts(ctx); err != nil || len(hosts) != 2 || hosts[0] != "a.example.com" {
		t.Fatal("hosts override", err)
	}
}
