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
