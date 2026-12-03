//go:build integration

package callback_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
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
	const privateDiagnostic = "tenant-b-private-diagnostic"
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); http.Error(w, privateDiagnostic, 503) }))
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
	t.Run("platform replay diagnostic", func(t *testing.T) {
		reg := callbackRegistry{repo: repo, pipeline: p, endpoints: ep}
		sessions := adminsession.NewStore(cache.NewLocal(), "test:session:", adminsession.TTLAdmin)
		users := adminuser.NewRepository(db, testdb.IDGen(t, db, "admin_user"))
		operator, err := users.Create(ctx, "p6-replay-test", "unused")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", operator.ID) })
		sid, err := sessions.CreateAdmin(ctx, operator.ID, operator.SessionVersion)
		if err != nil {
			t.Fatal(err)
		}
		api := adminapi.New(adminapi.Deps{Registry: reg, Users: users, AdminSession: sessions, Logger: slog.Default()})
		r := gin.New()
		api.Register(r.Group("/admin"))
		h := api.TenantAuthorizers()
		for _, route := range h.Routes("member", func(*gin.Context) int64 { return first }) {
			if route.Method == "GET" && route.Path == "/endpoint" {
				r.GET("/stale/:appid/endpoint", route.Handler)
			}
		}
		r.POST("/tenant/:appid/events/:id/replay", func(c *gin.Context) { h.ReplayEvent(c, callback.TenantScope{TenantID: second}) })
		r.GET("/tenant/events", func(c *gin.Context) { h.CallbackEvents(c, callback.TenantScope{TenantID: first}) })
		r.GET("/tenant/events/:id", func(c *gin.Context) { h.CallbackDetail(c, callback.TenantScope{TenantID: first}) })
		request := func(method, path string, code int) string {
			t.Helper()
			req := httptest.NewRequest(method, path, nil)
			req.AddCookie(&http.Cookie{Name: adminsession.CookieAdmin, Value: sid})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			var got struct{ Code int }
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Code != code {
				t.Fatalf("%s %s: %s", method, path, w.Body.String())
			}
			return w.Body.String()
		}
		// A passed the route guard before migration. The masked view must still read by (A, app).
		if body := request("GET", "/stale/"+app+"/endpoint", 200); !strings.Contains(body, `"data":null`) {
			t.Errorf("old tenant read new tenant endpoint: %s", body)
		}
		versions := mpversion.NewRepository(db, testdb.IDGen(t, db, "mp_version"))
		t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM mp_version WHERE authorizer_appid=?", app) })
		mp := mpdev.NewService(mpdev.Deps{Versions: versions})
		p.RegisterEvent(callback.EventWeappAuditSuccess, mpdev.NewAuditSuccessHandler(mp, slog.Default()))
		xml := "<xml><MsgType>event</MsgType><Event>weapp_audit_success</Event></xml>"
		raw, err := crypto.Encrypt([]byte(xml), testAppID)
		if err != nil {
			t.Fatal(err)
		}
		var eventID int64
		for i, status := range []int8{callback.StatusSucceeded, callback.StatusFailed} {
			if i == 1 {
				if err := versions.Insert(ctx, &mpversion.Version{AuthorizerAppID: app, Stage: mpversion.StageAuditing, UserVersion: "new-trial"}); err != nil {
					t.Fatal(err)
				}
			}
			e := &callback.Event{Source: callback.SourceAuthorizer, TenantID: &second, AuthorizerAppID: app, MsgType: "event", IdempotencyKey: fmt.Sprintf("p6-audit-%d", status), RawEncrypted: raw, ReceivedAt: time.Now()}
			if _, err := repo.InsertOrReclaim(ctx, e); err != nil {
				t.Fatal(err)
			}
			if err := repo.MarkProcessed(ctx, e.ID, status, "original"); err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("/tenant/%s/events/%d/replay", app, e.ID)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("POST", path, nil))
			if !strings.Contains(w.Body.String(), `"subCode":40915`) {
				t.Errorf("tenant replay status=%d: %s", status, w.Body)
			}
			rows, err := versions.List(ctx, app, false, 10, 0)
			if err != nil || len(rows) != i || (i == 1 && (rows[0].Stage != mpversion.StageAuditing || rows[0].UserVersion != "new-trial")) {
				t.Fatalf("tenant local replay modified versions: %v err=%v", rows, err)
			}
			eventID = e.ID
			row, err := repo.GetByID(ctx, e.ID)
			if err != nil || row.ProcessStatus != status || row.ProcessError != "original" {
				t.Fatalf("changed historical result: %+v %v", row, err)
			}
		}
		suffix := fmt.Sprintf("/%d", id)
		if !strings.Contains(request("GET", "/tenant/events"+suffix, 200), `"process_error":"已跳过处理"`) {
			t.Fatal("missing tenant skip summary")
		}
		platform := "/admin/platform/callback-events"
		request("POST", fmt.Sprintf("%s/%d/replay", platform, eventID), 200)
		row, err := versions.Latest(ctx, app)
		if err != nil || row.Stage != mpversion.StageAuditOK {
			t.Fatalf("platform local replay: %+v err=%v", row, err)
		}
		request("POST", platform+suffix+"/replay", 409)
		if hits.Load() != 1 {
			t.Fatalf("platform replay delivered %d times", hits.Load())
		}
		for _, path := range []string{platform + "?authorizer_appid=" + app, platform + suffix} {
			if !strings.Contains(request("GET", path, 200), privateDiagnostic) {
				t.Errorf("%s lost platform diagnostic", path)
			}
		}
		for _, path := range []string{"/tenant/events", "/tenant/events" + suffix} {
			body := request("GET", path, 200)
			if strings.Contains(body, privateDiagnostic) || !strings.Contains(body, `"process_error":"处理失败"`) {
				t.Errorf("%s exposes platform replay diagnostic", path)
			}
		}
	})
	t.Run("component namespace remains platform only", func(t *testing.T) {
		handler := &countingHandler{}
		p.Register(callback.InfoTypeComponentVerifyTicket, handler)
		in := authorizerIncoming(t, crypto, testAppID, ticketXML)
		in.AuthorizerAppID = app
		res, err := p.Process(ctx, in)
		if err != nil || res.Retriable || handler.calls != 1 {
			t.Fatalf("component handler calls=%d result=%v err=%v", handler.calls, res, err)
		}
		var eventID int64
		if err := db.QueryRow("SELECT id FROM callback_event WHERE authorizer_appid=? AND info_type=?", app, callback.InfoTypeComponentVerifyTicket).Scan(&eventID); err != nil {
			t.Fatal(err)
		}
		f := scope(second, nil)
		f.InfoType = callback.InfoTypeComponentVerifyTicket
		rows, err := repo.List(ctx, f)
		if err != nil || len(rows) != 0 {
			t.Errorf("tenant got %d component events, err=%v", len(rows), err)
		}
		if _, err := repo.GetFiltered(ctx, eventID, f); !errors.Is(err, callback.ErrEventNotFound) {
			t.Errorf("tenant component detail err=%v", err)
		}
		global, err := repo.GetByID(ctx, eventID)
		if err != nil || global.TenantID != nil || global.ProcessStatus != callback.StatusSucceeded {
			t.Errorf("invalid component snapshot or status, err=%v", err)
		}
	})
}

type callbackRegistry struct {
	adminapi.Registry
	repo      *callback.Repository
	pipeline  *callback.Pipeline
	endpoints adminapi.EndpointService
}

func (r callbackRegistry) Endpoints() adminapi.EndpointService  { return r.endpoints }
func (r callbackRegistry) Ready(context.Context) error          { return nil }
func (r callbackRegistry) CallbackRepo() adminapi.CallbackStore { return r.repo }
func (r callbackRegistry) Replayer(context.Context) (adminapi.Replayer, error) {
	return r.pipeline, nil
}
