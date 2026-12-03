//go:build integration

package callback_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/secretbox"
)

func TestMigratedCallbackKeepsSnapshotAndDestination(t *testing.T) {
	db := testdb.Open(t)
	ctx := context.Background()
	const app = "p6_snapshot"
	first, second, uid := int64(-6120), int64(-6121), int64(44)
	for _, id := range []int64{first, second} {
		testdb.Exec(t, db, "INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES (?,'test',1,NOW(6),NOW(6))", id)
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", id) })
	}
	testdb.Exec(t, db, "INSERT INTO authorizer(id,appid,tenant_id,created_at,updated_at) VALUES (?,?,?,?,NOW(6))", -6120, app, first, "2026-01-01")
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid=?", app) })
	for _, table := range []string{"callback_event", "authorizer_endpoint", "member_authorizer"} {
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM "+table+" WHERE authorizer_appid=?", app) })
	}
	testdb.Exec(t, db, "INSERT INTO member_authorizer(id,tenant_id,account_id,authorizer_appid,created_at,updated_at) VALUES (-6120,?,?,?,NOW(6),NOW(6))", first, uid, app)
	ids := testdb.IDGen(t, db, "callback_event", "authorizer_endpoint")
	auth := authorizer.NewRepository(db, ids)
	repo := callback.NewRepository(db, ids)
	box, err := secretbox.New("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	ep := dispatch.NewService(dispatch.NewRepository(db, ids), box)
	var hits atomic.Int32
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer old.Close()
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(200) }))
	defer next.Close()
	if _, err := ep.SaveAllowPrivate(ctx, app, old.URL, true); err != nil {
		t.Fatal(err)
	}
	_, crypto := newPipeline(t, repo)
	p := callback.NewPipeline(callback.PipelineDeps{Crypto: crypto, Repo: repo, TenantOf: auth.TenantOf, Logger: slog.Default(), MC: cache.NewLocal()})
	p.SetAuthorizerFallback(dispatch.NewForwarder(dispatch.ForwarderDeps{Endpoints: ep, Logger: slog.Default()}))
	in := authorizerIncoming(t, crypto, testAppID, textMsgXML)
	in.AuthorizerAppID = app
	if res, err := p.Process(ctx, in); err == nil || !res.Retriable {
		t.Fatalf("initial %+v %v", res, err)
	}
	scope := func(tid int64, uid *int64) callback.ListFilter {
		return callback.ListFilter{Scope: &callback.TenantScope{TenantID: tid, AccountID: uid}, Limit: 10, AuthorizerAppID: app}
	}
	// Global and historical NULL snapshots are visible only on the platform.
	for i, source := range []int8{callback.SourceComponent, callback.SourceAuthorizer} {
		testdb.Exec(t, db, `INSERT INTO callback_event(id,source,authorizer_appid,idempotency_key,received_at)
 VALUES (?,?,?,?,NOW(6))`, -6121-i, source, app, fmt.Sprintf("p6_null_%d", source))
	}
	f := scope(first, &uid)
	list, err := repo.List(ctx, f)
	if err != nil || len(list) != 1 || len(list[0].Payload) > 0 || list[0].RawEncrypted != "" {
		t.Fatalf("list %v %v", list, err)
	}
	id := list[0].ID
	for _, legacyID := range []int64{-6121, -6122} {
		if _, err := repo.GetFiltered(ctx, legacyID, f); !errors.Is(err, callback.ErrEventNotFound) {
			t.Fatalf("tenant read NULL snapshot: %v", err)
		}
		if _, err := repo.GetByID(ctx, legacyID); err != nil {
			t.Fatalf("platform read NULL snapshot: %v", err)
		}
	}
	wrongApp := f
	wrongApp.AuthorizerAppID = "p6_other_app"
	if _, err := repo.GetFiltered(ctx, id, wrongApp); !errors.Is(err, callback.ErrEventNotFound) {
		t.Fatalf("wrong replay app: %v", err)
	}
	e, err := repo.GetFiltered(ctx, id, f)
	if err != nil || len(e.Payload) == 0 || e.RawEncrypted == "" || e.TenantID == nil || *e.TenantID != first {
		t.Fatalf("detail %+v %v", e, err)
	}
	// A tenant replay can already have read e when the platform moves ownership.
	if _, err := auth.MoveOwnership(ctx, app, &second); err != nil {
		t.Fatal(err)
	}
	if _, err := ep.SaveAllowPrivate(ctx, app, next.URL, true); err != nil {
		t.Fatal(err)
	}
	if err := p.ReplayEvent(ctx, e, &first); err == nil || hits.Load() != 0 {
		t.Fatalf("stale replay %v, delivered %d", err, hits.Load())
	}
	if res, err := p.Process(ctx, in); err != nil || res.Retriable || hits.Load() != 0 {
		t.Fatalf("retry %+v %v delivered %d", res, err, hits.Load())
	}
	for _, f := range []callback.ListFilter{scope(first, &uid), scope(second, nil), scope(second, &uid)} {
		n, err := repo.CountByFilter(ctx, f)
		if err != nil || n != 0 {
			t.Fatalf("count=%d err=%v", n, err)
		}
		list, err := repo.List(ctx, f)
		if err != nil || len(list) != 0 {
			t.Fatalf("list %v %v", list, err)
		}
		if _, err := repo.GetFiltered(ctx, id, f); !errors.Is(err, callback.ErrEventNotFound) {
			t.Fatalf("out of scope detail: %v", err)
		}
	}
	latest, err := repo.GetFiltered(ctx, id, scope(first, nil))
	if err != nil || latest.ProcessStatus != callback.StatusSkipped || *latest.TenantID != first {
		t.Fatalf("reclaim %+v %v", latest, err)
	}
	if err := p.ReplayEvent(ctx, e, nil); err != nil || hits.Load() != 1 {
		t.Fatalf("platform replay %v, hits=%d", err, hits.Load())
	}
}
