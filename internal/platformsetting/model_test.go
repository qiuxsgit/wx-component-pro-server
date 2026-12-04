package platformsetting_test

import (
	"errors"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

func TestSettingsValidate(t *testing.T) {
	cases := []struct {
		name string
		s    platformsetting.Settings
		ok   bool
	}{
		{"默认值", platformsetting.Settings{TenantQuotaDefault: 1, SMSDailyLimit: 500}, true},
		{"额度 0 = 只能平台代建", platformsetting.Settings{TenantQuotaDefault: 0, SMSDailyLimit: 500}, true},
		{"短信 0 = 停发", platformsetting.Settings{TenantQuotaDefault: 1, SMSDailyLimit: 0}, true},
		{"上界", platformsetting.Settings{TenantQuotaDefault: platformsetting.MaxTenantQuota, SMSDailyLimit: platformsetting.MaxSMSDailyLimit}, true},
		{"额度负数", platformsetting.Settings{TenantQuotaDefault: -1, SMSDailyLimit: 500}, false},
		{"额度超上界", platformsetting.Settings{TenantQuotaDefault: platformsetting.MaxTenantQuota + 1, SMSDailyLimit: 500}, false},
		{"短信负数", platformsetting.Settings{TenantQuotaDefault: 1, SMSDailyLimit: -1}, false},
		{"短信超上界", platformsetting.Settings{TenantQuotaDefault: 1, SMSDailyLimit: platformsetting.MaxSMSDailyLimit + 1}, false},
	}
	for _, tc := range cases {
		err := tc.s.Validate()
		if tc.ok && err != nil {
			t.Errorf("%s: Validate() = %v, want nil", tc.name, err)
		}
		if !tc.ok && !errors.Is(err, platformsetting.ErrInvalid) {
			t.Errorf("%s: Validate() = %v, want ErrInvalid", tc.name, err)
		}
	}
}

func TestNormalizeConsoleURL(t *testing.T) {
	for input, want := range map[string]string{
		"": "", " https://Console.Example.com/ ": "https://console.example.com",
		"http://localhost:8083": "http://localhost:8083", "https://console.example.com:8443": "https://console.example.com:8443",
	} {
		if got, err := platformsetting.NormalizeConsoleURL(input); err != nil || got != want {
			t.Errorf("%q = %q, %v, want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"console.example.com", "https://user@console.example.com", "javascript:alert(1)", "https://console.example.com/login", "https://console.example.com?a=1", "https://console.example.com#fragment", "http://console.example.com"} {
		if _, err := platformsetting.NormalizeConsoleURL(input); !errors.Is(err, platformsetting.ErrInvalidConsoleURL) {
			t.Errorf("%q = %v, want ErrInvalidConsoleURL", input, err)
		}
	}
}
