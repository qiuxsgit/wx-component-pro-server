//go:build integration

package tenant_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestKeyBindingMigration(t *testing.T) {
	e := newEnv(t)
	ctx, db := t.Context(), e.db
	ids := testdb.IDGen(t, db, "tenant_access_key", "authorizer", "access_key_authorizer", "access_key_policy", "access_key_policy_binding")
	repo := tenant.NewRepository(db, ids)
	mode := func(want bool) {
		t.Helper()
		if got, err := repo.KeyPoliciesEnabled(ctx); err != nil || got != want {
			t.Fatalf("enabled=%t, want %t (%v)", got, want, err)
		}
	}
	count := func(want int, query string, args ...any) {
		t.Helper()
		var got int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+query, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %d, want %d (%v)", query, got, want, err)
		}
	}
	mode(false)
	count(0, "tenant_access_key")
	count(4, "access_key_policy WHERE tenant_id=-1 AND kind='system' AND code IN ('MessageSend','MessageTarget','TokenAccess','UserIdentity')")
	t.Cleanup(func() {
		testdb.Exec(t, db, "UPDATE access_key_policy_state SET enabled=0 WHERE id=-1")
		testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid IN ('wxMigrateMP','wxMigrateOA','wxMoved')")
		testdb.Exec(t, db, "DELETE FROM access_key_policy_binding WHERE key_id IN (SELECT id FROM tenant_access_key WHERE access_key LIKE 'migration-%')")
		testdb.Exec(t, db, "DELETE FROM access_key_authorizer WHERE key_id IN (SELECT id FROM tenant_access_key WHERE access_key LIKE 'migration-%')")
		testdb.Exec(t, db, "DELETE FROM tenant_access_key WHERE access_key LIKE 'migration-%'")
		testdb.Exec(t, db, "DELETE FROM access_key_policy WHERE tenant_id IN (SELECT id FROM tenant WHERE name LIKE ?)", namePrefix+"%")
	})
	noIDs := func(context.Context) (*idgen.Generator, error) { return nil, errors.New("unexpected Redis access") }
	for _, id := range []int{-1, -2, -3, -4} {
		var original string
		if err := db.QueryRow("SELECT document FROM access_key_policy WHERE id=?", id).Scan(&original); err != nil {
			t.Fatal(err)
		}
		testdb.Exec(t, db, `UPDATE access_key_policy SET document=JSON_ARRAY_APPEND(document,'$.Statement[0].Action','mp:MessageTarget') WHERE id=?`, id)
		err := tenant.MigrateKeyPolicies(ctx, db, noIDs)
		testdb.Exec(t, db, "UPDATE access_key_policy SET document=? WHERE id=?", original, id)
		if err == nil {
			t.Fatalf("activated altered preset %d without legacy keys", id)
		}
		mode(false)
	}
	if err := tenant.MigrateKeyPolicies(ctx, db, noIDs); err != nil {
		t.Fatalf("empty installation: %v", err)
	}
	mode(true)
	testdb.Exec(t, db, "UPDATE access_key_policy_state SET enabled=0 WHERE id=-1")
	create := func(name string) int64 {
		tn, err := e.tenants.Create(ctx, tenant.CreateParams{Name: namePrefix + name, OwnerAccountID: e.newAccount(t, name).ID})
		if err != nil {
			t.Fatal(err)
		}
		return tn.ID
	}
	tid, other := create("0401"), create("0402")
	for i, app := range []string{"wxMigrateMP", "wxMigrateOA", "wxMoved"} {
		id, err := ids.Next(ctx, "authorizer")
		if err != nil {
			t.Fatal(err)
		}
		testdb.Exec(t, db, `INSERT INTO authorizer(id,appid,account_type,tenant_id,tenant_bound_at,created_at,updated_at)
			VALUES(?,?,?,?,NOW(6),NOW(6),NOW(6))`, id, app, 2-i%2, tid)
	}
	save := func(name string, apps ...string) *tenant.AccessKey {
		k := &tenant.AccessKey{Key: "migration-" + name, AccessKeyConfig: tenant.AccessKeyConfig{Name: name, AppIDs: apps, AllowOATemplateSend: true}}
		if err := repo.SaveAccessKey(ctx, tid, k, "sealed"); err != nil {
			t.Fatal(err)
		}
		return k
	}
	k := save("expired", "wxMigrateMP", "wxMigrateOA", "wxMoved")
	revoked := save("revoked", "wxMigrateMP")
	empty := save("empty", "wxMoved")
	for mask := range 32 {
		name := fmt.Sprintf("mask-%02d", mask)
		key := &tenant.AccessKey{Key: "migration-" + name, AccessKeyConfig: tenant.AccessKeyConfig{
			Name: name, AppIDs: []string{"wxMigrateMP", "wxMigrateOA"}, AllowCode2Session: mask&1 != 0,
			AllowUnionID: mask&2 != 0, AllowSubscribeSend: mask&4 != 0, AllowOASubscribeSend: mask&8 != 0, AllowOATemplateSend: mask&16 != 0,
		}}
		if err := repo.SaveAccessKey(ctx, tid, key, "sealed"); err != nil {
			t.Fatal(err)
		}
	}
	testdb.Exec(t, db, "UPDATE tenant_access_key SET expires_at='2001-01-01',version=7 WHERE id=?", k.ID)
	if err := repo.RevokeAccessKey(ctx, tid, revoked.ID); err != nil {
		t.Fatal(err)
	}
	// A stale row for a previous workspace must not gain a policy.
	testdb.Exec(t, db, "UPDATE authorizer SET tenant_id=? WHERE appid='wxMoved'", other)
	migrate := func() error {
		return tenant.MigrateKeyPolicies(ctx, db, func(context.Context) (*idgen.Generator, error) { return ids, nil })
	}
	var doc []byte
	if err := db.QueryRow("SELECT document FROM access_key_policy WHERE code='MessageTarget'").Scan(&doc); err != nil {
		t.Fatal(err)
	}
	restore := func() {
		testdb.Exec(t, db, "UPDATE access_key_policy SET document=? WHERE code='MessageTarget'", string(doc))
	}
	t.Cleanup(restore)
	testdb.Exec(t, db, "UPDATE access_key_policy SET document=(SELECT x.document FROM (SELECT document FROM access_key_policy WHERE code='MessageSend' LIMIT 1) x) WHERE code='MessageTarget'")
	if err := migrate(); err == nil {
		t.Fatal("switched despite mismatched target policy")
	}
	mode(false)
	count(0, "access_key_policy_binding")
	count(0, "access_key_policy WHERE kind='legacy'")
	restore()
	// An incorrectly expanded target preset would also grant a token when reused independently.
	testdb.Exec(t, db, `UPDATE access_key_policy SET document=JSON_ARRAY_APPEND(document,'$.Statement[0].Action','wechat:GetAccessToken') WHERE id=-4`)
	if err := migrate(); err == nil {
		t.Fatal("accepted an expanded target policy")
	}
	mode(false)
	restore()

	// Simulate the last in-flight legacy save holding the same tenant lock.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var locked int64
	if err := tx.QueryRow("SELECT id FROM tenant WHERE id=? FOR UPDATE", tid).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- migrate() }()
	select {
	case err := <-done:
		t.Fatalf("cutover bypassed legacy write: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if _, err = tx.Exec("UPDATE tenant_access_key SET allow_code2session=1,version=version+1 WHERE id IN (?,?)", k.ID, revoked.ID); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	mode(true)
	count(1, "tenant_access_key WHERE id=? AND version=8 AND expires_at='2001-01-01' AND secret_enc='sealed' AND access_key='migration-expired'", k.ID)
	count(1, "tenant_access_key WHERE id=? AND version=3 AND revoked_at IS NOT NULL", revoked.ID)
	count(31, "access_key_policy WHERE tenant_id=? AND kind='legacy'", tid)
	count(0, "access_key_policy_binding WHERE key_id=? OR authorizer_appid='wxMoved'", empty.ID)
	count(8+31*5+3, "access_key_policy_binding")
	count(2+32, "access_key_policy_binding b JOIN access_key_policy p ON p.id=b.policy_id WHERE code='MessageTarget' AND authorizer_appid='wxMigrateMP'")
	count(0, "access_key_policy_binding WHERE authorizer_appid='wxmigratemp'")
	count(3+16*2, `access_key_policy_binding b JOIN access_key_policy p ON p.id=b.policy_id WHERE p.kind='legacy'
		AND JSON_CONTAINS(p.document,'"mp:Code2Session"','$.Statement[0].Action')`)
	if err := tenant.MigrateKeyPolicies(ctx, db, noIDs); err != nil {
		t.Fatal(err)
	}
	count(8+31*5+3, "access_key_policy_binding")
	k.Version = 8
	if err := repo.SaveAccessKey(ctx, tid, k, ""); !errors.Is(err, tenant.ErrKeyConflict) {
		t.Fatalf("legacy edit: %v", err)
	}
	if err := repo.SaveAccessKey(ctx, tid, &tenant.AccessKey{Key: "migration-new"}, "sealed"); !errors.Is(err, tenant.ErrKeyConflict) {
		t.Fatalf("legacy create: %v", err)
	}
	owners := authorizer.NewRepository(db, ids)
	for _, to := range []int64{other, tid} {
		if _, err := owners.MoveOwnership(ctx, "wxMigrateMP", &to); err != nil {
			t.Fatal(err)
		}
	}
	count(0, "access_key_authorizer WHERE authorizer_appid='wxMigrateMP'")
	count(0, "access_key_policy_binding WHERE authorizer_appid='wxMigrateMP'")
	count(33*2-1, "access_key_policy_binding WHERE authorizer_appid='wxMigrateOA'")
	testdb.Exec(t, db, "DELETE FROM access_key_policy_binding WHERE key_id=?", k.ID)
	if err := migrate(); err != nil {
		t.Fatal(err)
	}
	count(0, "access_key_policy_binding WHERE key_id=?", k.ID)
	count(31*2+1, "access_key_policy_binding")
}
