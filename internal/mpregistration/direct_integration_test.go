//go:build integration

package mpregistration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type directClient func(wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error)

func (f directClient) RegisterMiniProgram(_ context.Context, _ string, req wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
	return f(req)
}

var personal = DirectInput{Kind: Personal, WXUser: "fake_wx_01"}
var corporate = DirectInput{Kind: Enterprise, Name: "测试企业", CodeType: 1, Code: "91330100DEMO123456", LegalPersonaName: "王某", LegalPersonaWechat: "fake_legal01"}

const fakeApp = "wx0123456789abcdef"

func directFixture(t *testing.T, client directClient) (*Service, *Repository) {
	t.Helper()
	svc, r := registrationFixture(t, &testWeChat{})
	svc.deps.Box, _ = secretbox.New(strings.Repeat("11", 32))
	svc.deps.Direct = client
	svc.deps.ComponentToken = func(context.Context) (string, error) { return "fake-token", nil }
	svc.deps.Phone = func(context.Context) (string, error) { return "4001234000", nil }
	svc.deps.Claims = authorizer.NewRepository(r.db, r.ids)
	testdb.Exec(t, r.db, `INSERT INTO authorizer_token(id,authorizer_appid,refresh_token,created_at,updated_at) VALUES(-9901,?,'fake',NOW(6),NOW(6))`, fakeApp)
	testdb.Exec(t, r.db, `INSERT INTO admin_user(id,username,password_hash,created_at,updated_at) VALUES(1201,'demo_registration','fake',NOW(6),NOW(6))`)
	t.Cleanup(func() {
		testdb.Exec(t, r.db, "DELETE FROM authorizer WHERE appid=?", fakeApp)
		testdb.Exec(t, r.db, "DELETE FROM authorizer_token WHERE authorizer_appid=?", fakeApp)
		testdb.Exec(t, r.db, "DELETE FROM admin_user WHERE username='demo_registration'")
	})
	return svc, r
}
func registrationNotice(person bool, status int) *callback.Message {
	info := "<wxuser>fake_wx_01</wxuser>"
	if !person {
		info = "<code>91330100DEMO123456</code><code_type>1</code_type><name>测试企业</name><legal_persona_name>王某</legal_persona_name><legal_persona_wechat>fake_legal01</legal_persona_wechat>"
	}
	raw := fmt.Sprintf("<xml><AppId>wxcomponent</AppId><InfoType>notify_third_fasteregister</InfoType><appid>%s</appid><auth_code>sample</auth_code><status>%d</status><info>%s</info></xml>", fakeApp, status, info)
	return &callback.Message{InfoType: NotifyRegistration, AppID: "wxcomponent", Raw: []byte(raw)}
}

var platform = Actor{Platform: true, TenantID: 9101, AccountID: 1201}

func TestDirectPersonalSharedAndEncrypted(t *testing.T) {
	ctx := t.Context()
	count := 0
	svc, r := directFixture(t, func(req wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
		count++
		if !req.Personal || !req.Query && req.Phone != "4001234000" || req.Query && req.TaskID != "task_id_001" {
			t.Fatalf("request %+v", req)
		}
		status := 0
		return wxopen.RegistrationResponse{TaskID: "task_id_001", AuthorizeURL: "https://mp.weixin.qq.com/verification", Status: &status}, nil
	})
	result, err := svc.StartDirect(ctx, owner, personal)
	if err != nil || result.Attempt == nil || result.Attempt.AuthorizeURL == "" || result.Attempt.Status != Awaiting {
		t.Fatalf("create %+v %v", result, err)
	}
	id := result.Attempt.ID
	second, err := svc.StartDirect(ctx, platform, personal)
	if err != nil || second.Conflict == nil || second.Conflict.AttemptID != id || count != 1 {
		t.Fatalf("duplicate %+v %v", second, err)
	}
	var ciphertext string
	if err = r.db.QueryRow("SELECT direct_data FROM mp_registration_attempt WHERE id=?", id).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	rows, total, err := svc.Search(ctx, platform, Filter{Kind: Personal, Status: string(Awaiting), Keyword: "fa", Limit: 10})
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatal(total, err)
	}
	raw, _ := json.Marshal(rows)
	for _, secret := range []string{"fake_wx_01", "https://mp.weixin", "task_id_001"} {
		if strings.Contains(string(raw)+ciphertext, secret) {
			t.Fatal("unmasked list or plaintext payload")
		}
	}
	if _, err = svc.Get(ctx, Actor{TenantID: 9102, AccountID: 1201}, id); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = svc.Cancel(ctx, platform, id); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	a, err := svc.Refresh(ctx, platform, id)
	if err != nil || a.AuthorizeURL == "" || count != 2 {
		t.Fatal(a, err)
	}
	if _, err = svc.Refresh(ctx, platform, id); !errors.Is(err, ErrNotReady) {
		t.Fatal(err)
	}
	for _, s := range []int{0, 0, 1001} {
		if err = svc.Handle(ctx, registrationNotice(true, s)); err != nil {
			t.Fatal(err)
		}
	}
	a, err = svc.Get(ctx, otherOwner, id)
	if err != nil || a.Status != Succeeded || a.AppID != fakeApp || a.AuthorizeURL != "" || len(a.Events) < 3 {
		t.Fatal(a, err)
	}
	ok, err := attached(ctx, r.db, 9101, fakeApp)
	if err != nil || !ok {
		t.Fatal("missing ownership", err)
	}
}
func TestDirectCallbackBeforeCreateResponse(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		t.Run(fmt.Sprint(revoke), func(t *testing.T) {
			ctx := t.Context()
			var svc *Service
			var r *Repository
			svc, r = directFixture(t, func(req wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
				if revoke {
					testdb.Exec(t, r.db, "UPDATE admin_user SET status=0 WHERE id=1201")
				}
				if err := svc.Handle(ctx, registrationNotice(false, 0)); err != nil {
					t.Fatal(err)
				}
				return wxopen.RegistrationResponse{}, context.DeadlineExceeded
			})
			result, err := svc.StartDirect(ctx, platform, corporate)
			if err != nil {
				t.Fatal(err)
			}
			a := result.Attempt
			if a.AppID != fakeApp || revoke && (a.Recovery != contactPlatform || a.Status != Partial) || !revoke && a.Status != Succeeded {
				t.Fatal(a)
			}
			ok, err := attached(ctx, r.db, 9101, fakeApp)
			if err != nil || ok == revoke {
				t.Fatalf("unexpected ownership %v, %v", ok, err)
			}
		})
	}
}
func TestDirectReviewAndDelayedNotice(t *testing.T) {
	ctx := t.Context()
	svc, r := directFixture(t, func(req wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
		return wxopen.RegistrationResponse{}, context.DeadlineExceeded
	})
	a, err := svc.StartDirect(ctx, owner, personal)
	if err != nil || a.Attempt.Status != Unknown {
		t.Fatal(a, err)
	}
	no := false
	resolve := Resolution{Created: &no, Evidence: "模拟核实凭证"}
	if _, err = svc.Resolve(ctx, owner, a.Attempt.ID, resolve); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	closed, err := svc.Resolve(ctx, platform, a.Attempt.ID, resolve)
	if err != nil || closed.Status != Failed {
		t.Fatal(closed, err)
	}
	b, err := svc.StartDirect(ctx, owner, personal)
	if err != nil || b.Attempt == nil {
		t.Fatal(b, err)
	}
	if err = svc.Handle(ctx, registrationNotice(true, 0)); err != nil {
		t.Fatal(err)
	}
	after, err := svc.Get(ctx, owner, b.Attempt.ID)
	if err != nil || after.Status != Unknown || after.AppID != "" {
		t.Fatal(after, err)
	}
	yes := true
	a2, err := svc.Resolve(ctx, platform, b.Attempt.ID, Resolution{Created: &yes, AppID: fakeApp, Evidence: "模拟核实凭证"})
	if err != nil || a2.Status != Partial || a2.Recovery != authorizeExisting {
		t.Fatal(a2, err)
	}
	if ok, err := attached(ctx, r.db, owner.TenantID, fakeApp); err != nil || ok {
		t.Fatal("manual appid claimed account", err)
	}
}

func TestDirectUntrustedVerificationLink(t *testing.T) {
	ctx := t.Context()
	svc, _ := directFixture(t, func(req wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
		status := 0
		res := wxopen.RegistrationResponse{TaskID: "fake", Status: &status}
		if !req.Query {
			res.AuthorizeURL = "https://mp.weixin.qq.com.invalid/qr"
		}
		return res, nil
	})
	result, err := svc.StartDirect(ctx, owner, personal)
	if err != nil || result.Attempt.Status != Unknown || result.Attempt.AuthorizeURL != "" {
		t.Fatal(result, err)
	}
	a, err := svc.Refresh(ctx, owner, result.Attempt.ID)
	if err != nil || a.Status != Unknown || a.AuthorizeURL != "" {
		t.Fatal(a, err)
	}
}

func TestDirectCrossWorkspaceAndExpiredLink(t *testing.T) {
	ctx := t.Context()
	svc, r := directFixture(t, func(req wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
		status := 0
		return wxopen.RegistrationResponse{TaskID: "fake", Status: &status, AuthorizeURL: "https://mp.weixin.qq.com/identity"}, nil
	})
	testdb.Exec(t, r.db, `INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES(9102,'other',1202,NOW(6),NOW(6))`)
	t.Cleanup(func() { testdb.Exec(t, r.db, "DELETE FROM tenant WHERE id=9102") })
	first, err := svc.StartDirect(ctx, owner, personal)
	if err != nil {
		t.Fatal(err)
	}
	other := platform
	other.TenantID = 9102
	rejected, err := svc.StartDirect(ctx, other, personal)
	if !errors.Is(err, ErrConflict) || rejected.Conflict != nil || rejected.Attempt != nil {
		t.Fatal("unexpected cross-space result", rejected, err)
	}
	testdb.Exec(t, r.db, "UPDATE mp_registration_attempt SET expires_at=NOW(6)-INTERVAL 1 SECOND WHERE id=?", first.Attempt.ID)
	expired, err := svc.Get(ctx, owner, first.Attempt.ID)
	if err != nil || expired.Status != Unknown || expired.AuthorizeURL != "" {
		t.Fatal(expired, err)
	}
	items, total, err := svc.Search(ctx, owner, Filter{Limit: 10, Status: string(Unknown)})
	if err != nil || total != 1 || items[0].Status != Unknown {
		t.Fatal(items, total, err)
	}
}

func TestDirectAuthorizedAfterNotice(t *testing.T) {
	ctx := t.Context()
	svc, r := directFixture(t, func(wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
		return wxopen.RegistrationResponse{}, nil
	})
	created, err := svc.StartDirect(ctx, owner, corporate)
	if err != nil {
		t.Fatal(err)
	}
	m := registrationNotice(false, 0)
	m.Raw = []byte(strings.Replace(string(m.Raw), "<auth_code>sample</auth_code>", "", 1))
	if err = svc.Handle(ctx, m); err != nil {
		t.Fatal(err)
	}
	a, err := svc.Get(ctx, owner, created.Attempt.ID)
	if err != nil || a.Status != Partial || a.Recovery != authorizeExisting {
		t.Fatal(a, err)
	}
	testdb.Exec(t, r.db, `INSERT INTO authorizer(id,appid,account_type,auth_status,authorized_at,created_at,updated_at)
		VALUES(-9910,?,2,1,NOW(6),NOW(6),NOW(6))`, fakeApp)
	if err = svc.RecoverAuthorized(ctx, fakeApp); err != nil {
		t.Fatal(err)
	}
	a, err = svc.Get(ctx, owner, created.Attempt.ID)
	if err != nil || a.Status != Succeeded {
		t.Fatal(a, err)
	}
}

func TestSupplementalAuthorizationDoesNotReclaimAfterUnbind(t *testing.T) {
	ctx := t.Context()
	svc, r := directFixture(t, func(wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
		return wxopen.RegistrationResponse{}, nil
	})
	created, err := svc.StartDirect(ctx, owner, corporate)
	if err != nil {
		t.Fatal(err)
	}
	m := registrationNotice(false, 0)
	m.Raw = []byte(strings.Replace(string(m.Raw), "<auth_code>sample</auth_code>", "", 1))
	if err = svc.Handle(ctx, m); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, r.db, `INSERT INTO authorizer(id,appid,account_type,auth_status,authorized_at,created_at,updated_at)
		VALUES(-9910,?,2,1,NOW(6),NOW(6),NOW(6))`, fakeApp)
	accounts := authorizer.NewRepository(r.db, r.ids)
	scope := owner.scope("")
	scope.RequireAuthorization = true
	if _, err = accounts.ClaimRegisteredMiniProgram(ctx, fakeApp, scope); err != nil {
		t.Fatal(err)
	}
	if _, err = accounts.UnbindOwnership(ctx, fakeApp, owner.TenantID); err != nil {
		t.Fatal(err)
	}
	if err = svc.RecoverAuthorized(ctx, fakeApp); err != nil {
		t.Fatal(err)
	}
	a, err := svc.Refresh(ctx, owner, created.Attempt.ID)
	if err != nil || a.Status != Succeeded {
		t.Fatal(a, err)
	}
	if ok, err := attached(ctx, r.db, owner.TenantID, fakeApp); err != nil || ok {
		t.Fatal("old registration reclaimed an unbound account", err)
	}
}

type checkingExchange struct {
	*testWeChat
	check func()
}

func (c checkingExchange) ExchangeExpected(_ context.Context, _ string, app string) (string, error) {
	c.check()
	return app, nil
}

func TestDirectVisibleDuringExchange(t *testing.T) {
	ctx := t.Context()
	svc, _ := directFixture(t, func(wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
		return wxopen.RegistrationResponse{}, nil
	})
	created, err := svc.StartDirect(ctx, owner, corporate)
	if err != nil {
		t.Fatal(err)
	}
	svc.deps.Flow = checkingExchange{&testWeChat{}, func() {
		a, e := svc.Get(ctx, owner, created.Attempt.ID)
		if e != nil || a.Status != Processing || a.AppID != fakeApp {
			t.Fatal(a, e)
		}
	}}
	if err = svc.Handle(ctx, registrationNotice(false, 0)); err != nil {
		t.Fatal(err)
	}
}
