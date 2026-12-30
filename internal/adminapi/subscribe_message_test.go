package adminapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type subscribeToken struct{}

func (subscribeToken) Token(context.Context, string) (string, error) { return "token", nil }

func TestSubscribeUnknown(t *testing.T) {
	for _, reply := range []string{"{}", "{", "null", `{"errcode":null}`, "timeout", "redirect", `{"errcode":43101,"errmsg":"secret"}`, `{"errcode":45009}`, `{"errcode":40037}`} {
		t.Run(reply, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if reply == "timeout" {
					time.Sleep(220 * time.Millisecond)
					return
				}
				if reply == "redirect" {
					http.Redirect(w, r, "/replayed", http.StatusTemporaryRedirect)
					return
				}
				_, _ = fmt.Fprint(w, reply)
			}))
			defer server.Close()
			client := wxopen.NewClient(wxopen.WithBaseURL(server.URL), wxopen.WithHTTPClient(&http.Client{Timeout: 150 * time.Millisecond}))
			p := &fakeAuthorizers{profiles: []*authorizer.Profile{{AppID: "wx", AccountType: 2, AuthStatus: 1, FuncIDs: []int{18}}}}
			svc := mpdev.NewService(mpdev.Deps{Profiles: p, AuthToken: subscribeToken{}, Subscribe: client})
			_, err := svc.SendSubscribeMessage(t.Context(), "wx", mpdev.SubscribeMessage{ToUser: "one", TemplateID: "id", Data: map[string]mpdev.MessageValue{"thing1": {Value: "茶"}}}, func() error { return nil })
			wechatCalls := calls.Load()
			subCode, msg := adminapi.SubscribeFailure(err)
			if strings.Contains(msg+fmt.Sprint(err), "secret") {
				t.Fatal(msg, err)
			}
			if strings.HasPrefix(reply, `{"errcode":4`) {
				if subCode != 40005 || wechatCalls != 1 || !strings.Contains(msg, reply[11:16]) {
					t.Fatal(subCode, msg, wechatCalls)
				}
			} else if subCode != 50203 || wechatCalls != 1 {
				t.Fatal("结果未知时不得重发", subCode, wechatCalls)
			}
		})
	}
}

func TestSubscribeRoutes(t *testing.T) {
	r := mpRouterWith(t, &fakeMPDev{})
	if e := decode(t, doAuthed(r, "GET", "/api/admin/v1/authorizers/"+mpAppID+"/subscribe-messages/templates", "")); e.Code != 400 {
		t.Fatal(e)
	}
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // sqlmock
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = fmt.Fprint(w, `{"errcode":0}`)
	}))
	defer server.Close()
	p := &fakeAuthorizers{profiles: []*authorizer.Profile{{AppID: "wx", AccountType: 2, AuthStatus: 1, FuncIDs: []int{18}}}}
	svc := mpdev.NewService(mpdev.Deps{Profiles: p, AuthToken: subscribeToken{}, Subscribe: wxopen.NewClient(wxopen.WithBaseURL(server.URL))})
	reg := &fakeRegistry{initialized: true, mpdev: &fakeMPDev{SubscribeService: svc}}
	api := adminapi.New(adminapi.Deps{Registry: reg, Tenants: tenant.NewRepository(db, nil)})
	platform := newTestRouter(t, testEnv{initialized: true, loggedIn: true, tenants: tenant.NewRepository(db, nil), mpdev: &fakeMPDev{SubscribeService: svc}})
	m.ExpectQuery("SELECT a.appid,a.nick_name,a.tenant_bound_at.*admin_user").WithArgs(99, 1, mpAppID, mpAppID).WillReturnRows(sqlmock.NewRows([]string{"appid", "name", "bound"}))
	if e := decode(t, doAuthed(platform, "POST", "/api/admin/v1/authorizers/"+mpAppID+"/subscribe-messages/test-send?tenant_id=99", `{"touser":"one","template_id":"id","data":{"thing1":{"value":"茶"}}}`)); e.Code != 403 || calls.Load() != 0 {
		t.Fatal(e, calls.Load())
	}
	denied := false
	h := api.TenantAuthorizers().WithSubscribeChecks(func(*gin.Context) int64 { return 7 }, func(_ *gin.Context, k tenantperm.Key) error {
		if k != tenantperm.MPSubscribeSend || denied {
			return tenant.ErrForbidden
		}
		return nil
	})
	r = gin.New()
	var audit domainAudit
	found := 0
	for _, route := range h.Routes("read", nil) {
		if !strings.HasPrefix(route.Path, "/subscribe-messages/") {
			continue
		}
		found++
		want := tenantperm.Key("read")
		if route.Method == "POST" {
			want = tenantperm.MPSubscribeManage
		}
		if strings.HasSuffix(route.Path, "/test-send") {
			want = tenantperm.MPSubscribeSend
		}
		if route.Permission != want {
			t.Fatal(route)
		}
		r.Handle(route.Method, "/:tid/:appid"+route.Path, oplog.Middleware(&audit, string(want), func(*gin.Context) (oplog.Actor, oplog.Target) {
			return oplog.Actor{ID: 7, Type: oplog.ActorTenant}, oplog.Target{}
		}, slog.Default()), route.Handler)
	}
	if found != 7 {
		t.Fatal(found)
	}
	query := func(version int64) {
		m.ExpectQuery("SELECT a.appid,a.nick_name,a.tenant_bound_at.*tenant_member").WithArgs(8, 7, "wx", "wx").WillReturnRows(sqlmock.NewRows([]string{"appid", "name", "bound"}).AddRow("wx", "app", time.UnixMicro(version)))
	}
	const body = `{"touser":"recipient","template_id":"private","page":"index?key=hidden","data":{"thing1":{"value":"sensitive"}}`
	for path, payload := range map[string]string{
		"templates":        `{"tid":"1","kid_list":[1,2],"scene_desc":"付款"}`,
		"templates/delete": `{"template_id":"private"}`,
		"test-send":        body + "}",
	} {
		if e := decode(t, doAnon(r, "POST", "/8/wx/subscribe-messages/"+path, payload)); e.Code != 400 || calls.Load() != 0 {
			t.Fatal(path, e, calls.Load())
		}
	}
	run := func(extra string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/8/wx/subscribe-messages/test-send", strings.NewReader(body+extra+"}"))
		req.Header.Set("X-Workspace-Request", "1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		e := decode(t, w)
		if e.Code != want {
			t.Fatal(e)
		}
	}
	for _, extra := range []string{`,"url":"https://host"`, `,"kind":"oa_template"`, `,"appid":"other"`, `,"miniprogram":null`} {
		query(1)
		run(extra, 400)
	}
	denied = true
	query(1)
	run("", 403)
	denied = false
	query(1)
	query(2)
	run("", 403)
	if calls.Load() != 0 {
		t.Fatal("发送前授权校验失败时不得调用微信")
	}
	query(2)
	query(2)
	run("", 200)
	last := audit[len(audit)-1]
	b, _ := json.Marshal(last.Detail)
	if calls.Load() != 1 || last.Detail["template_id"] != "private" || last.Detail["result"] != "accepted" || strings.Contains(string(b), "recipient") || strings.Contains(string(b), "hidden") || strings.Contains(string(b), "sensitive") {
		t.Fatal(last)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
