package config_test

import (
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

func TestOAServiceOrigin(t *testing.T) {
	t.Setenv("OA_SERVICE_URL", "")
	t.Setenv("WX_COMPONENT_PRO_OA_SERVER_SERVICE_HOST", "10.0.1.2")
	t.Setenv("WX_COMPONENT_PRO_OA_SERVER_SERVICE_PORT", "8084")
	cfg, err := config.LoadTenantAuth()
	if err != nil || cfg.OAServiceURL != "http://10.0.1.2:8084" {
		t.Fatalf("cluster origin: %q, %v", cfg.OAServiceURL, err)
	}
	t.Setenv("OA_SERVICE_URL", "https://oa.internal")
	cfg, err = config.LoadTenantAuth()
	if err != nil || cfg.OAServiceURL != "https://oa.internal" {
		t.Fatalf("configured origin: %q, %v", cfg.OAServiceURL, err)
	}
}
