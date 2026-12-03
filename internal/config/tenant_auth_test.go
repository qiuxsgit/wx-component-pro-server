package config_test

import (
	"slices"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
)

func TestTenantAuthConfig(t *testing.T) {
	for _, name := range []string{"CAPTCHA_PROVIDER", "ALIYUN_SMS_ACCESS_KEY_ID", "ALIYUN_SMS_ACCESS_KEY_SECRET", "ALIYUN_SMS_SIGN_NAME", "ALIYUN_SMS_TEMPLATE_CODE"} {
		t.Setenv(name, "")
	}
	cfg, err := config.LoadTenantAuth()
	if err != nil || cfg.CaptchaProvider != "image" || cfg.SMS.Enabled() {
		t.Fatalf("defaults: provider=%q enabled=%t err=%v", cfg.CaptchaProvider, cfg.SMS.Enabled(), err)
	}

	t.Setenv("CAPTCHA_PROVIDER", "unsupported")
	if _, err := config.LoadTenantAuth(); err == nil || !strings.Contains(err.Error(), "CAPTCHA_PROVIDER") {
		t.Fatalf("unsupported provider err=%v", err)
	}
	t.Setenv("CAPTCHA_PROVIDER", "image")
	t.Setenv("ALIYUN_SMS_ACCESS_KEY_ID", "test-id")
	t.Setenv("ALIYUN_SMS_ACCESS_KEY_SECRET", "test-secret")
	if _, err := config.LoadTenantAuth(); err == nil || strings.Contains(err.Error(), "test-secret") {
		t.Fatalf("incomplete SMS configuration err=%v", err)
	}

	t.Setenv("ALIYUN_SMS_SIGN_NAME", "示例")
	t.Setenv("ALIYUN_SMS_TEMPLATE_CODE", "SMS_TEST")
	cfg, err = config.LoadTenantAuth()
	if err != nil || !cfg.SMS.Enabled() || cfg.SMS.TemplateCode != "SMS_TEST" {
		t.Fatalf("complete SMS configuration: enabled=%t err=%v", cfg.SMS.Enabled(), err)
	}
}

func TestTenantRedirectHosts(t *testing.T) {
	t.Setenv("USER_AUTH_REDIRECT_HOSTS", " one.example, ,two.example ")
	cfg, err := config.LoadTenantAuth()
	if err != nil || !slices.Equal(cfg.RedirectHosts, []string{"one.example", "two.example"}) {
		t.Fatalf("hosts=%v err=%v", cfg.RedirectHosts, err)
	}
}
