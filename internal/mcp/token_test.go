package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	for _, keys := range [][]string{{}, {readAI}, {readImage, writePricing}, {readCallbacks, "refresh_component_token"}} {
		in, err := normalizeTokenInput(TokenInput{Label: " 测试 ", Permissions: keys}, now)
		if err != nil || in.Label != "测试" {
			t.Fatalf("grants %v: %v", keys, err)
		}
	}
	if _, err := normalizeTokenInput(TokenInput{Label: "test"}, now); err == nil {
		t.Fatal("missing permissions accepted")
	}
	expiry := now.In(time.FixedZone("test", 3600)).Add(time.Second + 1234)
	in, err := normalizeTokenInput(TokenInput{Label: "test", Permissions: []string{readAI}, ExpiresAt: &expiry}, now)
	if err != nil || in.ExpiresAt.Location() != time.UTC || !in.ExpiresAt.Equal(now.Add(time.Second+1000)) {
		t.Fatalf("expiry not normalized: %v", err)
	}
	if _, err := normalizeTokenInput(TokenInput{Label: "test", Permissions: []string{readAI}, ExpiresAt: &now}, now); err == nil {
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

func TestRejectsNumericAndUnknownPermissions(t *testing.T) {
	for _, raw := range []string{`{"label":"test","permissions":1}`, `{"label":"test","permissions":null}`, `{"label":"test","permissions":["not_a_grant"]}`, `{"label":"test","permissions":["ai.read","ai.read"]}`} {
		var in TokenInput
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			continue
		}
		if _, err := normalizeTokenInput(in, time.Now()); err == nil {
			t.Errorf("invalid permissions accepted: %s", raw)
		}
	}
}
