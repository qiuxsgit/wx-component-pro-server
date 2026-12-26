//go:build integration

package authorizer_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
)

func TestOwnershipLifecycle(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	ids := testdb.IDGen(t, db, "authorizer", "authorizer_endpoint")
	r := authorizer.NewRepository(db, ids)
	box, err := secretbox.New("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	endpoints := dispatch.NewRepository(db, ids)
	ep := dispatch.NewService(endpoints, box)
	const app = "p4_claim"
	a, b := int64(-50031), int64(-50032)
	for _, tid := range []int64{a, b} {
		testdb.Exec(t, db, "INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES (?,'test',1,NOW(6),NOW(6))", tid)
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", tid) })
	}
	for _, table := range []string{"authorizer_token", "authorizer_endpoint", "member_authorizer", "operation_log", "callback_event"} {
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM "+table+" WHERE authorizer_appid=?", app) })
	}
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid=?", app) })
	if _, err := r.ClaimOwnership(ctx, app, &a); !errors.Is(err, authorizer.ErrNotFound) {
		t.Fatalf("missing credential: %v", err)
	}
	testdb.Exec(t, db, "INSERT INTO authorizer_token(id,authorizer_appid,refresh_token,created_at,updated_at) VALUES (-50031,?,'fake',NOW(6),NOW(6))", app)
	if _, err := ep.Save(ctx, app, "https://platform.example", true); err != nil {
		t.Fatal(err)
	}
	ch, err := r.ClaimOwnership(ctx, app, &a)
	if err != nil || ch.Previous != nil || *ch.Current != a {
		t.Fatalf("claim: %+v %v", ch, err)
	}
	if existing, err := ep.Get(ctx, app); err != nil || existing.URL != "https://platform.example" {
		t.Fatalf("first bind lost platform endpoint: %v %v", existing, err)
	}
	p, err := r.GetProfile(ctx, app)
	if err != nil || p.AuthStatus != authorizer.AuthStatusAuthorized || p.AuthorizedAt == nil {
		t.Fatalf("minimal profile %+v %v", p, err)
	}
	ch, err = r.ClaimOwnership(ctx, app, nil)
	if err != nil || *ch.Previous != a || *ch.Current != a {
		t.Fatalf("confirm: %+v %v", ch, err)
	}
	testdb.Exec(t, db, "INSERT INTO member_authorizer(id,tenant_id,account_id,authorizer_appid,created_at,updated_at) VALUES(-50031,?,1,?,NOW(6),NOW(6))", a, app)
	if _, err := ep.SaveForTenant(ctx, a, app, "https://notify.example", true); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "INSERT INTO operation_log(id,actor_type,actor_id,tenant_id,authorizer_appid,action,result,created_at) VALUES(-50031,2,1,?,?,'test',1,NOW(6))", a, app)
	testdb.Exec(t, db, "INSERT INTO callback_event(id,source,tenant_id,authorizer_appid,idempotency_key,received_at) VALUES(-50031,2,?,?,'p4_history',NOW(6))", a, app)
	count := func(table string, want int) {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE authorizer_appid=?", app).Scan(&n); err != nil || n != want {
			t.Fatalf("%s rows=%d want=%d err=%v", table, n, want, err)
		}
	}
	testdb.Exec(t, db, "UPDATE authorizer SET account_type=1 WHERE appid=?", app)
	binding, err := r.OABinding(ctx, a, app)
	if err != nil || binding == "" {
		t.Fatalf("initial binding: %q %v", binding, err)
	}
	if _, err := r.ClaimOwnership(ctx, app, &a); err != nil {
		t.Fatal(err)
	}
	if got, err := r.OABinding(ctx, a, app); err != nil || got != binding {
		t.Fatalf("same-tenant claim changed binding: %q → %q (%v)", binding, got, err)
	}
	count("member_authorizer", 1)
	count("authorizer_endpoint", 1)
	latest, _ := r.GetProfile(ctx, app)
	if !p.AuthorizedAt.Equal(*latest.AuthorizedAt) {
		t.Fatal("reclaim rewrote authorization timestamp")
	}
	testdb.Exec(t, db, "UPDATE authorizer SET unauthorized_at=tenant_bound_at WHERE appid=?", app)
	if _, err := r.ClaimOwnership(ctx, app, &b); !errors.Is(err, authorizer.ErrOwnedByOther) {
		t.Fatalf("equal timestamps: %v", err)
	}
	testdb.Exec(t, db, "UPDATE authorizer SET unauthorized_at=tenant_bound_at + INTERVAL 1 MICROSECOND WHERE appid=?", app)
	testdb.Exec(t, db, "CREATE TRIGGER p4_test_block_endpoint BEFORE DELETE ON authorizer_endpoint FOR EACH ROW BEGIN IF OLD.authorizer_appid='p4_claim' THEN SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='forced cleanup failure'; END IF; END")
	func() {
		defer testdb.Exec(t, db, "DROP TRIGGER p4_test_block_endpoint")
		if _, err := r.ClaimOwnership(ctx, app, &b); err == nil {
			t.Fatal("cleanup failure acknowledged")
		}
		owner, err := r.TenantOf(ctx, app)
		if err != nil || *owner != a {
			t.Fatal("wrong owner after rollback", err)
		}
		count("member_authorizer", 1)
		count("authorizer_endpoint", 1)
	}()
	ch, err = r.ClaimOwnership(ctx, app, &b)
	if err != nil || *ch.Previous != a || *ch.Current != b {
		t.Fatalf("stale ownership: %+v %v", ch, err)
	}
	count("member_authorizer", 0)
	count("authorizer_endpoint", 0)
	for _, tb := range []string{"operation_log", "callback_event"} {
		var tid int64
		if err := db.QueryRow("SELECT tenant_id FROM "+tb+" WHERE authorizer_appid=?", app).Scan(&tid); err != nil || tid != a {
			t.Fatalf("history %s changed: %d %v", tb, tid, err)
		}
	}
	if _, err := r.UnbindOwnership(ctx, app, a); !errors.Is(err, authorizer.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := ep.SaveForTenant(ctx, b, app, "https://new.example", true); err != nil {
		t.Fatal(err)
	}
	for _, op := range []func() error{
		func() error { _, err := ep.SaveForTenant(ctx, a, app, "https://old.example", true); return err },
		func() error { _, err := ep.RotateForTenant(ctx, a, app); return err },
		func() error { return ep.DeleteForTenant(ctx, a, app) },
	} {
		if err := op(); !errors.Is(err, authorizer.ErrNotFound) {
			t.Fatalf("stale endpoint write: %v", err)
		}
	}

	// Hold an uncommitted transfer on the same authorizer row. The queued old-tenant
	// writer must observe its new owner after COMMIT, even though it entered earlier.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("UPDATE authorizer SET tenant_id=? WHERE appid=?", a, app); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("DELETE FROM authorizer_endpoint WHERE authorizer_appid=?", app); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := ep.SaveForTenant(ctx, b, app, "https://late.example", true); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("old writer bypassed row lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, authorizer.ErrNotFound) {
		t.Fatal("queued writer", err)
	}
	count("authorizer_endpoint", 0)
	// Conversely, a tenant write already holding the lock commits before the real
	// platform migration; the migration must clean up that last write.
	entered, proceed := make(chan struct{}), make(chan struct{})
	writeDone, moveDone := make(chan error, 1), make(chan error, 1)
	go func() {
		writeDone <- endpoints.WithTenant(ctx, a, app, func(rows dispatch.Store) error {
			close(entered)
			<-proceed
			_, err := rows.Save(ctx, &dispatch.Row{AuthorizerAppID: app, URL: "https://last.example", SecretEnc: "test", PublicOnly: true}, false)
			return err
		})
	}()
	<-entered
	go func() { _, err := r.MoveOwnership(ctx, app, &b); moveDone <- err }()
	select {
	case err := <-moveDone:
		close(proceed)
		t.Fatalf("move bypassed endpoint row lock: move=%v write=%v", err, <-writeDone)
	case <-time.After(100 * time.Millisecond):
	}
	close(proceed)
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if err := <-moveDone; err != nil {
		t.Fatal(err)
	}
	count("authorizer_endpoint", 0)
	ch, err = r.UnbindOwnership(ctx, app, b)
	if err != nil || *ch.Previous != b || ch.Current != nil {
		t.Fatalf("unbind: %+v %v", ch, err)
	}
	count("authorizer_token", 1)
	testdb.Exec(t, db, "UPDATE tenant SET status=0 WHERE id=?", b)
	if _, err := r.ClaimOwnership(ctx, app, &b); !errors.Is(err, authorizer.ErrTenantDisabled) {
		t.Fatal("disabled target", err)
	}

	ch, err = r.ClaimOwnershipForPlatform(ctx, app, &b)
	if err != nil || ch.Previous != nil || *ch.Current != b {
		t.Fatalf("platform claim for disabled tenant: %+v %v", ch, err)
	}
	if _, err := r.ClaimOwnershipForPlatform(ctx, app, &a); !errors.Is(err, authorizer.ErrOwnedByOther) {
		t.Fatal("platform ordinary claim bypassed consent", err)
	}
	testdb.Exec(t, db, "UPDATE tenant SET status=2 WHERE id=?", b)
	if _, err := r.ClaimOwnershipForPlatform(ctx, app, &b); !errors.Is(err, tenant.ErrNotFound) {
		t.Fatal("deleted tenant", err)
	}
}

func TestReclaimFiling(t *testing.T) {
	db := testdb.Open(t)
	ctx := t.Context()
	r := authorizer.NewRepository(db, testdb.IDGen(t, db, "authorizer"))
	const app = "filing_reclaim"
	a, b := int64(-63112), int64(-63113)
	for _, tid := range []int64{a, b} {
		testdb.Exec(t, db, "INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES (?,'filing',1,NOW(6),NOW(6))", tid)
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", tid) })
	}
	testdb.Exec(t, db, "INSERT INTO authorizer(id,appid,account_type,tenant_id,tenant_bound_at,unauthorized_at,created_at,updated_at) VALUES (?, ?,2,?,NOW(6)-INTERVAL 2 DAY,NOW(6)-INTERVAL 1 DAY,NOW(6),NOW(6))", a, app, a)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid=?", app) })
	testdb.Exec(t, db, "INSERT INTO member_authorizer(id,tenant_id,account_id,authorizer_appid,created_at,updated_at) VALUES(?,?,1,?,NOW(6),NOW(6))", a, a, app)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM member_authorizer WHERE authorizer_appid=?", app) })
	var bound time.Time
	if err := db.QueryRow("SELECT tenant_bound_at FROM authorizer WHERE appid=?", app).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "INSERT INTO mp_filing_application(id,tenant_id,appid,active_appid,ownership,kind,state) VALUES (?,?,?,?,?,'combined','pending')", a, a, app, app, bound.UnixMicro())
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM mp_filing_application WHERE appid=?", app) })
	for _, fn := range []func(context.Context, string, *int64) (authorizer.OwnershipChange, error){r.ClaimOwnership, r.ClaimOwnershipForPlatform, r.MoveOwnership} {
		if ch, err := fn(ctx, app, &b); !errors.Is(err, authorizer.ErrFilingActive) || ch.Previous != nil {
			t.Fatalf("cross-tenant claim leaked owner or succeeded: %+v %v", ch, err)
		}
	}
	testdb.Exec(t, db, "UPDATE mp_filing_application SET sending=1,state='submitting' WHERE id=?", a)
	if _, err := r.ClaimOwnership(ctx, app, &a); err != nil {
		t.Fatal(err)
	}
	var got int64
	var assignments int
	if err := db.QueryRow("SELECT tenant_bound_at,ownership,(SELECT COUNT(*) FROM member_authorizer WHERE authorizer_appid=?) FROM authorizer JOIN mp_filing_application ON active_appid=authorizer.appid WHERE authorizer.appid=?", app, app).Scan(&bound, &got, &assignments); err != nil || got != bound.UnixMicro() || assignments != 0 {
		t.Fatalf("reclaim: %d %s %d %v", got, bound, assignments, err)
	}
	testdb.Exec(t, db, "UPDATE mp_filing_application SET state='draft',sending=0,snapshot_enc='old' WHERE id=?", a)
	testdb.Exec(t, db, "UPDATE authorizer SET unauthorized_at=tenant_bound_at+INTERVAL 1 MICROSECOND WHERE appid=?", app)
	if _, err := r.ClaimOwnershipForPlatform(ctx, app, &b); err != nil {
		t.Fatal(err)
	}
	var cleared bool
	if err := db.QueryRow("SELECT active_appid IS NULL AND snapshot_enc IS NULL AND state='discarded' FROM mp_filing_application WHERE id=?", a).Scan(&cleared); err != nil || !cleared {
		t.Fatalf("old draft retained: %v", err)
	}
}
