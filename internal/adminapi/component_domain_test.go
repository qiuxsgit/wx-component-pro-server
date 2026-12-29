package adminapi_test

import (
	"context"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

type domainAudit []oplog.Record

func (a *domainAudit) Append(_ context.Context, r oplog.Record) error { *a = append(*a, r); return nil }

func TestAdminComponentDomains(t *testing.T) {
	var audit domainAudit
	fake := &fakeMPDev{}
	r := newTestRouter(t, testEnv{initialized: true, loggedIn: true, mpdev: fake, oplog: &audit})
	const path = "/api/admin/v1/platform/domains/"
	for _, v := range []struct{ method, kind, body, field string }{
		{"GET", "server", "", "\"published\":null"},
		{"GET", "business/confirm-file", "", "\"file_content\":\"secret\""},
		{"POST", "business", `{"action":"add","include_published":false,"domains":["a.cn"]}`, "\"testing\":[]"},
		{"POST", "publish", `{"server":{"testing":[],"published":[]},"business":{"testing":[],"published":[]}}`, "\"status\":\"unknown\""},
	} {
		if e := decode(t, doAnon(r, v.method, path+v.kind, v.body)); e.Code != 401 {
			t.Fatal(e)
		}
		e := decode(t, doAuthed(r, v.method, path+v.kind, v.body))
		if e.Code != 200 || !strings.Contains(string(e.Data), v.field) {
			t.Fatal(e, string(e.Data))
		}
	}
	if len(audit) != 2 || audit[0].Action != "platform.domain.change" || audit[1].Action != "platform.domain.publish" || audit[1].ErrorCode == 0 {
		t.Fatal(audit)
	}
	for _, b := range []string{`{"action":"get","include_published":false}`, `{"action":"add","domains":["a.cn"]}`} {
		if e := decode(t, doAuthed(r, "POST", path+"server", b)); e.Code != 400 {
			t.Fatal(e)
		}
	}
}
