package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestDecryptCallbackEvent(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var tool toolDefinition
	for _, def := range platformTools(nil, nil, db, nil) {
		if def.name == "decrypt_callback_event" {
			tool = def
		}
	}
	if tool.run == nil || !tool.allowed([]string{"callback.decrypt"}) || tool.allowed([]string{readCallbacks, "replay_callback_event"}) || !validPermissions([]string{"callback.decrypt"}) {
		t.Fatal("independent permission required")
	}
	for _, arg := range []string{`{"id":42}`, `{"id":"-1"}`, `{"id":"1","raw":"secret"}`, `{"id":"1","replay":true}`} {
		if _, err := tool.run(t.Context(), json.RawMessage(arg), nil); err != errInvalidArguments {
			t.Fatal(arg, err)
		}
	}
	for _, tc := range []struct {
		raw, reason string
		want        []string
	}{
		{`<xml><InfoType>notify_3rd_wxa_auth</InfoType><appid>wx1234567890abcdef</appid><task_status>12</task_status><apply_status>2</apply_status><message><![CDATA[支付完成]]></message><taskid>secret-task-id</taskid><orderid>12345678900000</orderid></xml>`, "暂时无法核实微信状态，请刷新后再试", []string{`"apply_status":2`, `"task_status":12`, "支付完成", "暂时无法核实微信状态"}},
		{`{"InfoType":"notify_apply_icpfiling_result","beian_status":6,"mobile":"secret","nested":{"name":"secret"}}`, "wxopen: errcode=61004 errmsg=secret", []string{`"beian_status":6`, "61004"}},
		{`<xml><ComponentVerifyTicket>secret</ComponentVerifyTicket><AuthorizationCode>secret</AuthorizationCode><FromUserName>secret</FromUserName><Content>secret</Content><Event>subscribe</Event><unknown>secret</unknown></xml>`, "https://example.com/?token=secret", []string{"subscribe", "脱敏"}},
		{`<xml>secret`, "", []string{`"decode_status":"invalid"`}},
	} {
		b, _ := json.Marshal(map[string]any{"Raw": []byte(tc.raw), "Content": "secret", "AuthorizationCode": "secret"})
		mock.ExpectQuery("SELECT .* FROM callback_event WHERE id=").WithArgs(int64(9007199254740993)).WillReturnRows(sqlmock.NewRows([]string{"id", "source", "authorizer_appid", "info_type", "msg_type", "process_status", "received_at", "process_error", "payload"}).AddRow("9007199254740993", 1, "wxsecret12345678", "event", "", 2, "today", tc.reason, b))
		data, err := tool.run(t.Context(), json.RawMessage(`{"id":"9007199254740993"}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(data)
		s := string(raw)
		for _, key := range append(tc.want, "9007199254740993") {
			if !strings.Contains(s, key) {
				t.Fatalf("missing %s in %s", key, s)
			}
		}
		for _, key := range []string{"secret", "Raw", "12345678900000", "payload", "https://"} {
			if strings.Contains(s, key) {
				t.Fatal("unmasked", key, s)
			}
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
