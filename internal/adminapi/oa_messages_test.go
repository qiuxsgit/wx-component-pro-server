package adminapi_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
	"github.com/DATA-DOG/go-sqlmock"
)

func TestAdminOAMessages(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // sqlmock
	calls := 0
	oa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var req oaclient.MessageRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.TenantID != 7 || req.ActorID != 1 || req.AppID != "wxA" || req.Binding != "123" || req.Source != "admin" {
			t.Error("wrong admin scope")
		}
		if req.Action == "send" {
			if req.Kind != "oa_template" || req.TargetOwnership != "45" || strings.Contains(string(req.Payload), "target_ownership") {
				t.Error("wrong target")
			}
			_, _ = io.WriteString(w, `{"code":200,"data":{"accepted":true}}`)
			return
		}
		if req.Kind != "oa_subscribe" || req.Action != "public-templates" || !strings.Contains(string(req.Payload), `"limit":20`) {
			t.Error("wrong subscription query")
		}
		_, _ = io.WriteString(w, `{"code":200,"data":{"items":[],"total":0}}`)
	}))
	defer oa.Close()
	client, _ := oaclient.New(oa.URL, "ak_test", strings.Repeat("a", 32))
	var audit domainAudit
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, profiles: authorizer.NewRepository(db, nil), oaMessages: client, oplog: &audit})
	const base = "/api/admin/v1/authorizers/wxA/"
	const send = base + "template-messages/test-send"
	const body = `{"touser":"recipient","template_id":"private","data":{"thing1":{"value":"sensitive"}},"miniprogram":{"appid":"wxB","pagepath":"pages/a"},"target_ownership":"45"}`
	if e := decode(t, doAuthed(r, "GET", base+"subscription-notices/templates", "")); e.Code != 400 {
		t.Fatal(e)
	}
	binding := func(tid int) {
		rows := sqlmock.NewRows([]string{"bound"})
		if tid == 7 {
			rows.AddRow(time.UnixMicro(123))
		}
		m.ExpectQuery("SELECT a.tenant_bound_at").WithArgs("wxA", "wxA", tid).WillReturnRows(rows)
	}
	binding(9)
	if e := decode(t, doAuthed(r, "GET", base+"template-messages/targets?tenant_id=9", "")); e.SubCode != 40301 || calls != 0 {
		t.Fatal(e)
	}
	m.ExpectQuery("SELECT a.tenant_bound_at").WithArgs("wxA", "wxA", 7).WillReturnError(errors.New("private database error"))
	if e := decode(t, doAuthed(r, "GET", base+"template-messages/targets?tenant_id=7", "")); e.SubCode != 50200 || strings.Contains(e.Message, "private") || calls != 0 {
		t.Fatal(e, calls)
	}
	binding(7)
	if e := decode(t, doAuthed(r, "GET", base+"subscription-notices/public-templates?tenant_id=7&category_id=5", "")); e.Code != 200 {
		t.Fatal(e)
	}
	m.ExpectQuery("SELECT tenant_id").WithArgs("wxA").WillReturnRows(sqlmock.NewRows([]string{"tenant_id"}).AddRow(7))
	binding(7)
	if e := decode(t, doAuthed(r, "POST", send+"?tenant_id=7", body)); e.Code != 200 || calls != 2 {
		t.Fatal(e, calls)
	}
	if len(audit) != 1 || audit[0].Detail["result"] != "accepted" || audit[0].Detail["template_id"] != "private" {
		t.Fatal(audit)
	}
	for _, prefix := range []string{`{"kind":"oa_subscribe",`, `{"touser":"other",`, `{"target_ownership":"1",`} {
		m.ExpectQuery("SELECT tenant_id").WithArgs("wxA").WillReturnRows(sqlmock.NewRows([]string{"tenant_id"}).AddRow(7))
		binding(7)
		if e := decode(t, doAuthed(r, "POST", send+"?tenant_id=7", strings.Replace(body, "{", prefix, 1))); e.Code != 400 || calls != 2 {
			t.Fatal(e, calls)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
