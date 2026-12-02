package config_test

import (
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/config"
)

// setRequiredEnv 设置必填项，让用例只关注自己要断言的部分。
// 服务商四件套已不再走环境变量——它们由 setup 向导写进 system_config 表。
func setRequiredEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CONFIG_ENCRYPTION_KEY", strings.Repeat("ab", 32))
}

func TestLoadAppliesDefaults(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Port != "8080" {
		t.Errorf("Port = %q, want %q", cfg.Port, "8080")
	}
	if cfg.DB.Name != "wx_component_pro" {
		t.Errorf("DB.Name = %q, want %q", cfg.DB.Name, "wx_component_pro")
	}
	if cfg.Cache.Type != "local" {
		t.Errorf("Cache.Type = %q, want %q", cfg.Cache.Type, "local")
	}
	if cfg.IDGen.Offset != 1 || cfg.IDGen.Step != 1 {
		t.Errorf("IDGen = %+v, want offset=1 step=1", cfg.IDGen)
	}
}

func TestDSNCarriesParseTime(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("DB_USER", "root")
	t.Setenv("DB_PASSWORD", "pw")
	t.Setenv("DB_HOST", "10.0.0.1")
	t.Setenv("DB_PORT", "3307")
	t.Setenv("DB_NAME", "wxc")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	want := "root:pw@tcp(10.0.0.1:3307)/wxc?parseTime=true&charset=utf8mb4&loc=Local"
	if got := cfg.DB.DSN(); got != want {
		t.Fatalf("DSN() = %q, want %q", got, want)
	}
}

func TestLoadRequiresEncryptionKey(t *testing.T) {
	t.Setenv("CONFIG_ENCRYPTION_KEY", "")

	_, err := config.Load()
	if err == nil {
		t.Fatal("Load() error = nil, want non-nil")
	}
	if !strings.Contains(err.Error(), "CONFIG_ENCRYPTION_KEY") {
		t.Errorf("error = %v, want mention of CONFIG_ENCRYPTION_KEY", err)
	}
}

// 主密钥格式错误必须在启动期就报出来，而不是等到第一次解密才炸。
func TestLoadRejectsMalformedEncryptionKey(t *testing.T) {
	tests := map[string]string{
		"长度不足":  strings.Repeat("ab", 16),
		"非 hex": strings.Repeat("zz", 32),
	}
	for name, key := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CONFIG_ENCRYPTION_KEY", key)
			if _, err := config.Load(); err == nil {
				t.Fatal("Load() error = nil, want non-nil")
			}
		})
	}
}

func TestLoadSetupTokenFileDefault(t *testing.T) {
	setRequiredEnv(t)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Security.SetupTokenFile != "./data/initial-setup-token" {
		t.Errorf("SetupTokenFile = %q, want %q",
			cfg.Security.SetupTokenFile, "./data/initial-setup-token")
	}
}
