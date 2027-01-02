package projectmcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
)

func TestMPDraftConfirmationScope(t *testing.T) {
	p := mpdev.TemplateProject{ID: 3, Name: "App", Visibility: 2, Tenants: []mpdev.ProjectTenant{{ID: 1, Name: "private"}}}
	scope := mpdev.NewDraftScope(p, "source")
	if !scope.Matches(p, "source") || scope.Matches(p, "changed") {
		t.Fatal("wrong source")
	}
	p.Tenants = append(p.Tenants, mpdev.ProjectTenant{ID: 4})
	if scope.Matches(p, "source") {
		t.Fatal("share change")
	}
	action := PendingAction{DraftScope: scope, Arguments: json.RawMessage(`{}`)}
	data, _ := json.Marshal(action.Preview())
	if strings.Contains(string(data), "private") || strings.Contains(string(data), "TenantIDs") {
		t.Fatal(string(data))
	}
}

func TestMiniAppDirectTransport(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	calls := 0
	d := Services{MiniApp: func(_ context.Context, p PendingAction, _ string) (any, error) {
		calls++
		if p.AppID != "mp" || p.TokenVersion != 4 || p.Actor.UserID != 2 || p.Tool != "commit_mp_code" {
			t.Fatal(p)
		}
		return MPResult{"completed": true, "version_id": "12", "status": "committed"}, nil
	}}
	h := New(&project.Store{DB: db}, oplog.NewRepository(db, idgen.New(cache.NewLocal(), 1, 1)), func(context.Context) (string, error) { return "https://workspace.example", nil }, d)
	prepare := func(desc string) {
		mockScope(m, `{"grants":["mp.commit","mp.direct"],"appids":["mp"]}`, 1)
		m.ExpectQuery("SELECT a.appid,a.nick_name").WillReturnRows(sqlmock.NewRows(strings.Fields("appid name kind status funcs service verified bound")).AddRow("mp", "App", 2, 1, "[18]", false, true, time.UnixMicro(5)))
		m.ExpectQuery("SELECT name,content FROM oa_prompt").WillReturnRows(sqlmock.NewRows([]string{"name", "content"}).AddRow("project_direct_commit_mp_code", desc).AddRow("project_commit_mp_code", "old"))
	}
	for _, desc := range []string{"direct1", "direct2"} {
		prepare(desc)
		w := statsHTTP(h, `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
		if !strings.Contains(w.Body.String(), desc) || strings.Contains(w.Body.String(), "get_mcp_operation_result") {
			t.Fatal(w.Body)
		}
	}
	prepare("direct")
	m.ExpectExec("INSERT INTO operation_log").WillReturnResult(sqlmock.NewResult(1, 1))
	w := statsHTTP(h, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"commit_mp_code","arguments":{"appid":"mp","template_id":"0","user_version":"1"}}}`)
	if calls != 1 || !strings.Contains(w.Body.String(), "version_id") || strings.Contains(w.Body.String(), "confirm_url") {
		t.Fatal(w.Body)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMPLogOnlyRecordsValidIdentifiers(t *testing.T) {
	detail := map[string]any{}
	raw := json.RawMessage(`{"project_id":"secret","template_id":{"secret":1},"draft_id":"0","auto_release":"secret","status":"committed"}`)
	if !RecordMP(detail, raw, MPResult{"completed": false}) {
		t.Fatal("partial success")
	}
	data, _ := json.Marshal(detail)
	if string(data) != `{"draft_id":"0"}` {
		t.Fatal(string(data))
	}
}
