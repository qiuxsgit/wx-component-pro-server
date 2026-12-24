//go:build integration

package mcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestMCPTokenLifecycle(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	// Isolated test database only. A unique username and fixture ID
	// keep this fixture independent of other admin-user integration tests.
	owner := time.Now().UnixNano()
	testdb.Exec(t, db, `INSERT INTO admin_user(id,username,password_hash,status,role,created_at,updated_at) VALUES(?,?, '',1,'admin',NOW(6),NOW(6))`, owner, "test-mcp-"+strconv.FormatInt(owner, 10))
	t.Cleanup(func() {
		testdb.Exec(t, db, `DELETE FROM mcp_function_grant WHERE token_kind='platform' AND token_id IN (SELECT id FROM mcp_tokens WHERE created_by=?)`, owner)
		testdb.Exec(t, db, `DELETE FROM mcp_tokens WHERE created_by=?`, owner)
		testdb.Exec(t, db, `DELETE FROM admin_user WHERE id=?`, owner)
	})
	ids := testdb.IDGen(t, db, "mcp_tokens", "mcp_function_grant")
	svc := mcp.NewTokenService(mcp.NewTokenRepository(db, ids))
	keys := []string{"ai.delete", "ai.read", "image.read", "pricing.read"}
	expiry := time.Now().Add(time.Hour)
	issued, err := svc.IssueToken(ctx, owner, mcp.TokenInput{Label: "test", Permissions: keys, ExpiresAt: &expiry})
	if err != nil || issued.Secret == "" || issued.Version != 1 {
		t.Fatalf("issue returned invalid result: %v", err)
	}
	var hash []byte
	if err := db.QueryRow(`SELECT token_hash FROM mcp_tokens WHERE id=?`, issued.ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(issued.Secret))
	if string(hash) != string(want[:]) {
		t.Fatal("stored token is not the SHA-256 digest")
	}
	for i := 0; i < 2; i++ {
		identity, err := svc.Authenticate(ctx, issued.Secret)
		if err != nil || identity.OwnerID != owner || !slices.Equal(identity.Permissions, keys) || identity.TokenID != strconv.FormatInt(issued.ID, 10) {
			t.Fatalf("invalid authentication result: %+v, %v", identity, err)
		}
	}
	items, err := svc.ListTokens(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, item := range items {
		found = found || item.ID == issued.ID && item.LastUsedAt != nil && item.Status == "active"
	}
	encoded, err := json.Marshal(items)
	if err != nil || !found || strings.Contains(string(encoded), issued.Secret) || strings.Contains(string(encoded), `"secret"`) {
		t.Fatal("list failed to expose safe token metadata")
	}
	testdb.Exec(t, db, `UPDATE admin_user SET status=0 WHERE id=?`, owner)
	if _, err := svc.Authenticate(ctx, issued.Secret); !errors.Is(err, mcp.ErrUnauthenticated) {
		t.Fatalf("disabled issuer: %v", err)
	}
	testdb.Exec(t, db, `UPDATE admin_user SET status=1 WHERE id=?`, owner)
	testdb.Exec(t, db, `UPDATE mcp_tokens SET expires_at=? WHERE id=?`, time.Now().Add(-time.Hour).UTC(), issued.ID)
	if _, err := svc.Authenticate(ctx, issued.Secret); !errors.Is(err, mcp.ErrUnauthenticated) {
		t.Fatalf("expired token: %v", err)
	}
	testdb.Exec(t, db, `UPDATE mcp_tokens SET expires_at=NULL WHERE id=?`, issued.ID)
	if _, err := svc.UpdateToken(ctx, issued.ID, 1, []string{"callback.read"}); err != nil {
		t.Fatal(err)
	}
	identity, err := svc.Authenticate(ctx, issued.Secret)
	if err != nil || identity.Version != 2 || !slices.Equal(identity.Permissions, []string{"callback.read"}) {
		t.Fatalf("changed grants %v %v", identity, err)
	}
	if _, err := svc.RevokeToken(ctx, issued.ID, 1); !errors.Is(err, mcp.ErrTokenChanged) {
		t.Fatalf("stale revoke: %v", err)
	}
	revoked, err := svc.RevokeToken(ctx, issued.ID, 2)
	if err != nil || revoked.RevokedAt == nil || revoked.Version != 3 || revoked.Status != "revoked" {
		t.Fatalf("revoke: %+v, %v", revoked, err)
	}
	if _, err := svc.Authenticate(ctx, issued.Secret); !errors.Is(err, mcp.ErrUnauthenticated) {
		t.Fatalf("revoked token: %v", err)
	}
}
