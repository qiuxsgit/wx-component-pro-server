package platformsetting

import (
	"errors"
	"testing"
)

func TestNormalizeSettingValueGFSURL(t *testing.T) {
	for input, want := range map[string]string{
		"https://gfs.example.com/": "https://gfs.example.com",
		"http://localhost:8080/":   "http://localhost:8080",
	} {
		got, err := normalizeSettingValue(KeyGFSURL, input)
		if err != nil || got != want {
			t.Errorf("normalizeSettingValue(%q) = %q, %v, want %q", input, got, err, want)
		}
	}
	for _, input := range []string{
		"gfs.example.com",
		"https://user@gfs.example.com",
		"javascript:alert(1)",
		"https://gfs.example.com/path",
		"https://gfs.example.com?x=1",
		"https://gfs.example.com#fragment",
		"http://gfs.example.com",
	} {
		if _, err := normalizeSettingValue(KeyGFSURL, input); !errors.Is(err, ErrInvalid) {
			t.Errorf("normalizeSettingValue(%q) = %v, want ErrInvalid", input, err)
		}
	}
}

func TestNormalizeToAPIsCallbackURL(t *testing.T) {
	const key = "toapis_callback_url"
	const callback = "https://open.example.com/callback/toapis"
	for input, want := range map[string]string{"": "", " " + callback + " ": callback} {
		if got, err := normalizeSettingValue(key, input); err != nil || got != want {
			t.Errorf("normalizeSettingValue(%q) = %q, %v", input, got, err)
		}
	}
	for _, input := range []string{"http://example.com/callback", "https://user@example.com/callback", callback + "#fragment", "/callback/toapis"} {
		if _, err := normalizeSettingValue(key, input); !errors.Is(err, ErrInvalid) {
			t.Errorf("normalizeSettingValue(%q) = %v, want ErrInvalid", input, err)
		}
	}
}

func TestDomainSettings(t *testing.T) {
	for _, key := range []string{"console_origin", "oa_console_origin", "project_mcp_origin"} {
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
