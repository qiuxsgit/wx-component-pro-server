package config_test

import (
	"slices"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
)

func TestTenantAuthConfig(t *testing.T) {
	t.Setenv("CAPTCHA_PROVIDER", "")
	t.Setenv("ALIYUN_SMS_ACCESS_KEY_ID", "obsolete-config")
	cfg, err := config.LoadTenantAuth()
	if err != nil || cfg.CaptchaProvider != "image" {
		t.Fatalf("obsolete credential affected startup: %v", err)
	}
	t.Setenv("CAPTCHA_PROVIDER", "unsupported")
	if _, err := config.LoadTenantAuth(); err == nil || !strings.Contains(err.Error(), "CAPTCHA_PROVIDER") {
		t.Fatalf("unsupported provider err=%v", err)
	}
}

func TestTenantRedirectHosts(t *testing.T) {
	t.Setenv("USER_AUTH_REDIRECT_HOSTS", " one.example, ,two.example ")
	cfg, err := config.LoadTenantAuth()
	if err != nil || !slices.Equal(cfg.RedirectHosts, []string{"one.example", "two.example"}) {
		t.Fatalf("hosts=%v err=%v", cfg.RedirectHosts, err)
	}
}

func TestTenantPublicOrigins(t *testing.T) {
	t.Setenv("USER_AUTH_PUBLIC_ORIGINS", " https://www.example.com, ,http://localhost:8082 ")
	cfg, err := config.LoadTenantAuth()
	if err != nil || !slices.Equal(cfg.PublicOrigins, []string{"https://www.example.com", "http://localhost:8082"}) {
		t.Fatalf("origins=%v err=%v", cfg.PublicOrigins, err)
	}
	for _, value := range []string{"*", "//example.com", "https://www.example.com/", "https://user@www.example.com", "https://www.example.com?x=1"} {
		t.Setenv("USER_AUTH_PUBLIC_ORIGINS", value)
		if _, err := config.LoadTenantAuth(); err == nil || !strings.Contains(err.Error(), "USER_AUTH_PUBLIC_ORIGINS") {
			t.Errorf("origin %q: err=%v", value, err)
		}
	}
}
