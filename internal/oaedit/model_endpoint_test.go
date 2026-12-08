package oaedit

import (
	"errors"
	"testing"
)

func TestModelEndpointTrust(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"http://gateway.internal:8585/v1/chat/completions", true},
		{"http://gateway.internal:8586/v1/chat/completions", false},
		{"https://gateway.internal:8585/v1/chat/completions", true},
		{"http://localhost:8585/v1/chat/completions", false},
		{"https://127.0.0.1/v1/chat/completions", false},
		{"https://[::ffff:127.0.0.1]/v1/chat/completions", false},
		{"https://example.com/v1/chat/completions?api_key=opaque", false},
		{"https://user@example.com/v1/chat/completions", false},
		{"https://example.com/v1/chat/completions", true},
	} {
		_, _, err := parseModelEndpoint(tc.url, "http://gateway.internal:8585/known")
		if (err == nil) != tc.want {
			t.Errorf("%s: %v", tc.url, err)
		}
	}
}

func TestModelDecimalPrecision(t *testing.T) {
	for _, invalid := range []string{"", "-1", "1e3", "NaN", "12345678901", "10.123456789"} {
		if validModelDecimal(invalid) {
			t.Errorf("accepted %q", invalid)
		}
	}
	for _, valid := range []string{"0", "0.00000001", "9999999999.99999999", "1.25"} {
		if !validModelDecimal(valid) {
			t.Errorf("rejected %q", valid)
		}
	}
}

func TestModelRejectsInvalidKey(t *testing.T) {
	repo := &ModelRepository{}
	if _, err := repo.sealKey("test\nkey"); !errors.Is(err, ErrModelKeyInvalid) {
		t.Fatalf("expected form validation error, got %v", err)
	}
}
