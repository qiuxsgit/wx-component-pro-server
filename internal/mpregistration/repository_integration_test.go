//go:build integration

package mpregistration

import (
	"context"
	"errors"
	"net/url"
	"os"
	"sync/atomic"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type testWeChat struct {
	calls atomic.Int32
	run   func() (wxopen.FastRegistration, error)
}

func (w *testWeChat) FastRegisterMiniProgram(_ context.Context, _, _ string) (wxopen.FastRegistration, error) {
	w.calls.Add(1)
	return w.run()
}

func (*testWeChat) ComponentAppID() string                        { return "wxcomponent" }
func (*testWeChat) Token(context.Context, string) (string, error) { return "fake-token", nil }
func (*testWeChat) ExchangeExpected(_ context.Context, _ string, appid string) (string, error) {
	return appid, nil
}
func (*testWeChat) ClaimRegisteredMiniProgram(_ context.Context, _ string, scope authorizer.RegistrationScope) (authorizer.OwnershipChange, error) {
	return authorizer.OwnershipChange{Current: &scope.TenantID}, nil
}

const source = "wxregistration001"

var owner = Actor{TenantID: 9101, AccountID: 1201}
var otherOwner = Actor{TenantID: 9101, AccountID: 1202}

func registrationFixture(t *testing.T, w *testWeChat) (*Service, *Repository) {
	t.Helper()
	db := testdb.Open(t)
	ids := testdb.IDGen(t, db, "mp_registration_attempt", "authorizer")
	if addr := os.Getenv("WXC_REGISTRATION_TEST_REDIS"); addr != "" {
		redis := cache.NewRedis(addr, "", 0)
		if err := redis.Ping(t.Context()); err != nil {
			t.Fatal(err)
		}
		ids = idgen.New(redis, 1, 1)
	}
	repo := NewRepository(db, ids)
	testdb.Exec(t, db, "INSERT INTO account(id,phone,created_at,updated_at) VALUES (1201,'13800009101',NOW(6),NOW(6)),(1202,'13800009102',NOW(6),NOW(6))")
	testdb.Exec(t, db, "INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES (9101,'registration',1201,NOW(6),NOW(6))")
	testdb.Exec(t, db, "INSERT INTO tenant_member(id,tenant_id,account_id,role,created_at,updated_at) VALUES (9201,9101,1201,1,NOW(6),NOW(6)),(9202,9101,1202,2,NOW(6),NOW(6))")
	testdb.Exec(t, db, "INSERT INTO tenant_role_permission(id,tenant_id,role,permission_key,created_at,updated_at) VALUES (9201,9101,2,'mp.registration.manage',NOW(6),NOW(6))")
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM tenant_role_permission WHERE tenant_id=9101")
		testdb.Exec(t, db, "DELETE FROM tenant_member WHERE tenant_id=9101")
		testdb.Exec(t, db, "DELETE FROM tenant WHERE id=9101")
		testdb.Exec(t, db, "DELETE FROM account WHERE id IN (1201,1202)")
	})
	testdb.Exec(t, db, `INSERT INTO authorizer(id,appid,tenant_id,account_type,auth_status,service_type,nick_name,verify_type,func_ids,raw_info,created_at,updated_at)
	    VALUES (-9001,?,9101,1,1,2,'来源公众号',0,'[27]','{"verify_type_info":{"id":0}}',NOW(6),NOW(6)),
	           (-9002,'wxregistration002',9101,1,1,2,'缺认证记录',0,'[27]','{}',NOW(6),NOW(6)),
	           (-9003,'wxregistration003',9101,1,1,2,'缺权限',0,'[1]','{"verify_type_info":{"id":0}}',NOW(6),NOW(6)),
	           (-9004,'wxregistration004',9101,2,1,0,'小程序',0,'[27]','{"verify_type_info":{"id":0}}',NOW(6),NOW(6))`, source)
	t.Cleanup(func() {
		testdb.Exec(t, db, "DELETE FROM mp_registration_attempt WHERE tenant_id=9101")
		testdb.Exec(t, db, "DELETE FROM authorizer WHERE id BETWEEN -9004 AND -9001")
	})
	svc := New(Deps{Store: repo, WeChat: w, Tokens: w, Flow: w, Claims: w, Hosts: func(context.Context) ([]string, error) { return []string{"portal.example"}, nil }})
	return svc, repo
}

func start(t *testing.T, svc *Service, actor Actor, acknowledge int64) StartResult {
	t.Helper()
	got, err := svc.Start(t.Context(), actor, source, "https://portal.example", acknowledge)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func stateFromLink(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := url.Parse(u.Query().Get("redirect_uri"))
	if err != nil || redirect.Host != "portal.example" || u.Query().Get("copy_wx_verify") != "0" || u.Query().Get("appid") != source {
		t.Fatalf("invalid registration URL: %v", err)
	}
	return redirect.Query().Get("state")
}

func allowRegistration(context.Context) error { return nil }

func TestRegistrationSources(t *testing.T) {
	svc, _ := registrationFixture(t, &testWeChat{})
	items, err := svc.ListSources(t.Context(), owner.TenantID)
	if err != nil || len(items) != 1 || items[0].AppID != source {
		t.Fatalf("items=%v err=%v", items, err)
	}
	for _, origin := range []string{"https://not-portal.example", "https://portal.example/other", "https://portal.example/?x=1"} {
		if _, err = svc.Start(t.Context(), owner, source, origin, 0); !errors.Is(err, ErrOrigin) {
			t.Fatalf("origin %q: %v", origin, err)
		}
	}
}

func TestRegistrationHistory(t *testing.T) {
	svc, repo := registrationFixture(t, &testWeChat{})
	const registered = "wxregistrationhistory"
	testdb.Exec(t, repo.db, `INSERT INTO authorizer(id,appid,tenant_id,account_type,auth_status,created_at,updated_at)
		VALUES (-9451,?,9101,2,1,NOW(6),NOW(6))`, registered)
	t.Cleanup(func() {
		testdb.Exec(t, repo.db, `DELETE FROM mp_registration_attempt WHERE id BETWEEN -9455 AND -9450`)
		testdb.Exec(t, repo.db, `DELETE FROM authorizer WHERE appid=?`, registered)
	})
	testdb.Exec(t, repo.db, `INSERT INTO mp_registration_attempt
		(id, tenant_id, account_id, source_appid, source_name, state_hash, status, registration_appid, recovery, expires_at, created_at, updated_at)
		VALUES (-9451,9101,1201,?,'最新', UNHEX(REPEAT('00',32)),'processing',?,'authorize_existing',NOW(6)-INTERVAL 1 MINUTE,NOW(6),NOW(6)),
		       (-9452,9101,1201,?,'同一时间',UNHEX(REPEAT('00',32)),'awaiting_confirmation','','',NOW(6)-INTERVAL 1 MINUTE,NOW(6),NOW(6)),
		       (-9450,9101,1201,?,'最旧',UNHEX(REPEAT('00',32)),'cancelled','','',NOW(6),NOW(6)-INTERVAL 1 HOUR,NOW(6)),
		       (-9454,9101,1202,?,'其他成员',UNHEX(REPEAT('00',32)),'cancelled','','',NOW(6),NOW(6),NOW(6)),
		       (-9455,9102,1201,?,'其他空间',UNHEX(REPEAT('00',32)),'cancelled','','',NOW(6),NOW(6),NOW(6))`, source, registered, source, source, source, source)
	items, total, err := svc.List(t.Context(), owner, 2, 0)
	if err != nil || total != 4 || len(items) != 2 || items[0].ID != -9451 || items[0].Status != Succeeded ||
		items[1].ID != -9452 || items[1].Status != Expired {
		t.Fatalf("first page: %+v, %d, %v", items, total, err)
	}
	detail, err := svc.Get(t.Context(), owner, -9451)
	if err != nil || detail.CreatedAt.IsZero() || !detail.CreatedAt.Equal(items[0].CreatedAt) || detail.Status != items[0].Status {
		t.Fatalf("detail=%+v list=%+v err=%v", detail, items[0], err)
	}
	items, total, err = svc.List(t.Context(), otherOwner, 2, 2)
	if err != nil || total != 4 || len(items) != 2 || items[0].ID != -9454 || items[1].ID != -9450 {
		t.Fatalf("second page: %+v, %d, %v", items, total, err)
	}
	items, total, err = svc.List(t.Context(), Actor{TenantID: 9999, AccountID: owner.AccountID}, 2, 0)
	if err != nil || total != 0 || items == nil || len(items) != 0 {
		t.Fatalf("empty page: %+v, %d, %v", items, total, err)
	}
}

func TestRegistrationDurableConfirm(t *testing.T) {
	entered, finish := make(chan struct{}), make(chan struct{})
	w := &testWeChat{run: func() (wxopen.FastRegistration, error) {
		close(entered)
		<-finish
		return wxopen.FastRegistration{AppID: "wxnew", AuthorizationCode: "new-code"}, nil
	}}
	svc, repo := registrationFixture(t, w)
	attempt := start(t, svc, owner, 0)
	state := stateFromLink(t, attempt.URL)
	id := attempt.Attempt.ID
	if _, err := svc.Confirm(t.Context(), otherOwner, id, state, "ticket", "", allowRegistration); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other member confirm: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		got, err := svc.Confirm(t.Context(), owner, id, state, "ticket", "req-1", allowRegistration)
		if err == nil && got.Status != Succeeded {
			err = errors.New("winner did not finish the attempt")
		}
		done <- err
	}()
	<-entered
	reopened := New(Deps{Store: repo, WeChat: w, Tokens: w, Flow: w, Claims: w})
	again, err := reopened.Confirm(t.Context(), owner, id, state, "ticket", "", allowRegistration)
	if err != nil || again.Status != Processing {
		t.Fatalf("concurrent confirmation: %+v, %v", again, err)
	}
	during, err := reopened.Cancel(t.Context(), owner, id)
	if err != nil || during.Status != Processing {
		t.Fatalf("cancel in progress: %+v, %v", during, err)
	}
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	end, err := reopened.Get(t.Context(), owner, id)
	if err != nil || end.Status != Succeeded || end.AppID != "wxnew" || w.calls.Load() != 1 {
		t.Fatalf("end=%+v, err=%v, calls=%d", end, err, w.calls.Load())
	}
	second := start(t, svc, owner, 0)
	if _, err := svc.Confirm(t.Context(), owner, second.Attempt.ID, stateFromLink(t, second.URL), "ticket", "", allowRegistration); !errors.Is(err, ErrTicket) || w.calls.Load() != 1 {
		t.Fatalf("same ticket on another attempt: %v, calls=%d", err, w.calls.Load())
	}
}

func TestRegistrationConfirmStates(t *testing.T) {
	w := &testWeChat{run: func() (wxopen.FastRegistration, error) { return wxopen.FastRegistration{}, context.DeadlineExceeded }}
	svc, repo := registrationFixture(t, w)
	initial := start(t, svc, owner, 0)
	state := stateFromLink(t, initial.URL)
	unknown, err := svc.Confirm(t.Context(), owner, initial.Attempt.ID, state, "uncertain-ticket", "req-unknown", allowRegistration)
	if err != nil || unknown.Status != Unknown || unknown.RequestID != "req-unknown" {
		t.Fatalf("unknown=%+v error=%v", unknown, err)
	}
	for _, acknowledge := range []int64{0, initial.Attempt.ID + 10} {
		conflict := start(t, svc, otherOwner, acknowledge).Conflict
		if conflict == nil || conflict.Kind != "review_required" || conflict.AttemptID != initial.Attempt.ID {
			t.Fatalf("unknown conflict=%+v", conflict)
		}
	}
	next := start(t, svc, otherOwner, initial.Attempt.ID)
	if next.Attempt == nil {
		t.Fatal("explicit acknowledgement did not release the slot")
	}
	testdb.Exec(t, repo.db, `UPDATE mp_registration_attempt SET expires_at=NOW(6)-INTERVAL 1 SECOND WHERE id=?`, next.Attempt.ID)
	late, err := svc.Confirm(t.Context(), otherOwner, next.Attempt.ID, stateFromLink(t, next.URL), "late-ticket", "", allowRegistration)
	if err != nil || late.Status != Expired {
		t.Fatalf("expired=%+v error=%v", late, err)
	}
	current := start(t, svc, owner, 0)
	cancelled, err := svc.Cancel(t.Context(), owner, current.Attempt.ID)
	if err != nil || cancelled.Status != Cancelled {
		t.Fatalf("cancel=%+v error=%v", cancelled, err)
	}
	if _, err := svc.Confirm(t.Context(), owner, current.Attempt.ID, stateFromLink(t, current.URL), "cancelled-ticket", "", allowRegistration); err != nil || w.calls.Load() != 1 {
		t.Fatalf("cancelled ticket: %v, calls=%d", err, w.calls.Load())
	}
	w.run = func() (wxopen.FastRegistration, error) {
		return wxopen.FastRegistration{}, &wxopen.APIError{ErrCode: 61057}
	}
	rejected := start(t, svc, owner, 0)
	result, err := svc.Confirm(t.Context(), owner, rejected.Attempt.ID, stateFromLink(t, rejected.URL), "wechat-rejected", "", allowRegistration)
	if err != nil || result.Status != Failed || result.Message != "微信还有一笔注册正在处理，请稍后再试" {
		t.Fatalf("rejected=%+v error=%v", result, err)
	}
}

func TestRegistrationRevokedAfterRecheck(t *testing.T) {
	w := &testWeChat{run: func() (wxopen.FastRegistration, error) {
		return wxopen.FastRegistration{AppID: "wxnew", AuthorizationCode: "new-code"}, nil
	}}
	svc, repo := registrationFixture(t, w)
	attempt := start(t, svc, owner, 0)
	result, err := svc.Confirm(t.Context(), owner, attempt.Attempt.ID, stateFromLink(t, attempt.URL), "revoked-ticket", "",
		func(context.Context) error {
			testdb.Exec(t, repo.db, "UPDATE tenant_member SET role=3 WHERE tenant_id=9101 AND account_id=1201")
			return nil
		})
	if err != nil || result.Status != Failed || w.calls.Load() != 0 {
		t.Fatalf("lost membership at acquisition: %+v err=%v calls=%d", result, err, w.calls.Load())
	}
}

func TestRegistrationBindingRechecksScope(t *testing.T) {
	for _, name := range []string{"valid", "member changed", "app revoked"} {
		t.Run(name, func(t *testing.T) {
			w := &testWeChat{}
			_, repo := registrationFixture(t, w)
			const app = "wxnewregistration"
			testdb.Exec(t, repo.db, `INSERT INTO authorizer_token(id,authorizer_appid,refresh_token,created_at,updated_at)
				VALUES(-9005,?,'fake',NOW(6),NOW(6))`, app)
			t.Cleanup(func() {
				testdb.Exec(t, repo.db, "DELETE FROM authorizer WHERE appid=?", app)
				testdb.Exec(t, repo.db, "DELETE FROM authorizer_token WHERE authorizer_appid=?", app)
			})
			w.run = func() (wxopen.FastRegistration, error) {
				switch name {
				case "member changed":
					testdb.Exec(t, repo.db, "UPDATE tenant_member SET role=3 WHERE tenant_id=9101 AND account_id=1201")
				case "app revoked":
					testdb.Exec(t, repo.db, "INSERT INTO authorizer(id,appid,auth_status,created_at,updated_at) VALUES(-9005,?,0,NOW(6),NOW(6))", app)
				}
				return wxopen.FastRegistration{AppID: app, AuthorizationCode: "fake"}, nil
			}
			svc := New(Deps{Store: repo, WeChat: w, Tokens: w, Flow: w,
				Claims: authorizer.NewRepository(repo.db, repo.ids), Hosts: func(context.Context) ([]string, error) { return []string{"portal.example"}, nil }})
			started := start(t, svc, owner, 0)
			result, err := svc.Confirm(t.Context(), owner, started.Attempt.ID, stateFromLink(t, started.URL), "binding-test", "", allowRegistration)
			if err != nil {
				t.Fatal(err)
			}
			if name == "valid" {
				var tenantID int64
				var accountType int8
				err := repo.db.QueryRow("SELECT tenant_id,account_type FROM authorizer WHERE appid=?", app).Scan(&tenantID, &accountType)
				if err != nil || result.Status != Succeeded || tenantID != owner.TenantID || accountType != 2 {
					t.Fatalf("claim result=%+v tenant=%d type=%d err=%v", result, tenantID, accountType, err)
				}
			} else {
				if result.Status != Partial || result.Recovery != contactPlatform || result.AppID != app {
					t.Fatalf("recovery = %+v", result)
				}
				bound, err := attached(t.Context(), repo.db, owner.TenantID, app)
				if err != nil || bound {
					t.Fatalf("unauthorized binding: %t, %v", bound, err)
				}
			}
		})
	}
}
