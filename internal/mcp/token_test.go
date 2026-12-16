package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMCPTokenSecret(t *testing.T) {
	secret, hash, err := newTokenSecret()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "wxcp_mcp_") || len(secret) != 52 || hash != sha256.Sum256([]byte(secret)) || !validTokenSecret(secret) {
		t.Fatal("invalid secret format or stored digest")
	}
	if got := tokenFingerprint(hash); got != hex.EncodeToString(hash[:4]) {
		t.Fatal("fingerprint does not match digest")
	}
	for _, v := range []string{"", secret + "=", secret[:51], "wxcp_mcp_" + strings.Repeat("!", 43)} {
		if validTokenSecret(v) {
			t.Fatal("accepted malformed secret")
		}
	}
}

func TestMCPTokenInput(t *testing.T) {
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	for i := uint32(0); i <= 8; i++ {
		in, err := normalizeTokenInput(TokenInput{Label: " 测试 ", Permissions: &i}, now)
		if (err == nil) != (i <= 7) || err == nil && in.Label != "测试" {
			t.Fatalf("mask %d: unexpected result %v", i, err)
		}
	}
	if _, err := normalizeTokenInput(TokenInput{Label: "test"}, now); err == nil {
		t.Fatal("missing permission mask accepted")
	}
	mask := uint32(1)
	expiry := now.In(time.FixedZone("test", 3600)).Add(time.Second + 1234)
	in, err := normalizeTokenInput(TokenInput{Label: "test", Permissions: &mask, ExpiresAt: &expiry}, now)
	if err != nil || in.ExpiresAt.Location() != time.UTC || !in.ExpiresAt.Equal(now.Add(time.Second+1000)) {
		t.Fatalf("expiry not normalized: %v", err)
	}
	if _, err := normalizeTokenInput(TokenInput{Label: "test", Permissions: &mask, ExpiresAt: &now}, now); err == nil {
		t.Fatal("accepted an already expired token")
	}
}

func TestMCPTokenBearer(t *testing.T) {
	for _, tc := range []struct {
		headers []string
		want    string
	}{
		{nil, ""}, {[]string{"Bearer abc", "Bearer def"}, ""}, {[]string{"Basic abc"}, ""},
		{[]string{"Bearer abc def"}, ""}, {[]string{"bEaReR abc"}, "abc"},
	} {
		got, err := BearerToken(http.Header{"Authorization": tc.headers})
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Fatalf("headers %q: %q, %v", tc.headers, got, err)
		}
	}
}
