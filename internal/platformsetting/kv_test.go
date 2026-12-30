package platformsetting

import (
	"errors"
	"testing"
)

func TestStorageKeysCannotBeEdited(t *testing.T) {
	for _, key := range []string{"gfs_url", "gfs_app_id", "GFS_APP_SECRET", "gfs_public_read_secret"} {
		if _, err := new(Repository).UpdateSetting(t.Context(), key, nil, ""); !errors.Is(err, ErrSettingNotFound) {
			t.Fatal(key, err)
		}
	}
}

func TestRetiredCallbackCannotBeEdited(t *testing.T) {
	if _, err := new(Repository).UpdateSetting(t.Context(), "toapis_callback_url", nil, ""); !errors.Is(err, ErrSettingNotFound) {
		t.Fatal(err)
	}
}

func TestDomainSettings(t *testing.T) {
	for _, key := range []string{"console_origin", "oa_console_origin", "oa_auth_origin", "project_mcp_origin", "integration_origin", "wechat_callback_origin"} {
		got, err := normalizeSettingValue(key, " https://APP.Example.com/ ")
		if err != nil || got != "https://app.example.com" {
			t.Errorf("%s: got %q, %v", key, got, err)
		}
		for _, bad := range []string{"https://user@example.com", "https://example.com/path", "https://*.example.com", "http://example.com"} {
			if _, err := normalizeSettingValue(key, bad); !errors.Is(err, ErrInvalid) {
				t.Errorf("%s accepted %q", key, bad)
			}
		}
	}
	got, err := normalizeSettingValue("user_auth_redirect_hosts", " A.example.com, b.example.com,a.example.com ")
	if err != nil || got != "a.example.com,b.example.com" {
		t.Errorf("hosts %q, %v", got, err)
	}
	for _, bad := range []string{"https://example.com", "*.example.com", "a.example.com:443", "example.com/abc", "-x.example.com"} {
		if _, err := normalizeSettingValue("user_auth_redirect_hosts", bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted host %q", bad)
		}
	}
}

func TestPublicOriginSettings(t *testing.T) {
	got, err := normalizeSettingValue("user_auth_public_origins", " https://WWW.example.com/,http://localhost:8082, https://www.example.com ")
	if err != nil || got != "https://www.example.com,http://localhost:8082" {
		t.Fatalf("origins %q %v", got, err)
	}
	for _, v := range []string{"*", "https://www.example.com,https://user@other.com", "https://example.com/doc", "https://example.com?x=1", "https://bad.example:99999"} {
		if _, err := normalizeSettingValue("user_auth_public_origins", v); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %q", v)
		}
	}
	for _, v := range []string{"http://localhost:8082", "https://auth", "https://auth.example.com:99999", "https://auth.example.com,https://other.example.com"} {
		if _, err := normalizeSettingValue("oa_auth_origin", v); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %q", v)
		}
	}
}

func TestAgencyMenu(t *testing.T) {
	for _, v := range []string{"0", "1", "true", "", "2"} {
		_, err := normalizeSettingValue("show_agency_ads", v)
		if (err == nil) != (v == "0" || v == "1") {
			t.Fatalf("value %q: %v", v, err)
		}
	}
}

func TestFilingPhone(t *testing.T) {
	for _, v := range []string{"13800000000", "010-87654321", ""} {
		got, err := normalizeSettingValue(KeyMPFilingPhone, " "+v+" ")
		if err != nil || got != v {
			t.Fatal(err)
		}
	}
	if _, err := normalizeSettingValue(KeyMPFilingPhone, "bad"); !errors.Is(err, ErrInvalid) {
		t.Fatal("invalid phone")
	}
}
