package adminapi_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const draftBody = `{"draft_id":"0","draft_created_at":55,"project_id":"3","user_version":"edited","user_desc":"new","ext_json":"{\"extAppid\":\"forged\",\"ext\":{\"n\":42}}"}`

type draftSpy struct {
	*fakeMPDev
	draftCalls int
}

func (s *draftSpy) Drafts(ctx context.Context) ([]wxopen.TemplateDraft, error) {
	s.draftCalls++
	return s.fakeMPDev.Drafts(ctx)
}

type draftRegistry struct {
	*fakeRegistry
	svc *draftSpy
}

func (r draftRegistry) MPDev(context.Context) (adminapi.MPDevService, error) {
	return r.svc, nil
}

func draftFixture(t *testing.T, recheck func(*gin.Context) bool) (*gin.Engine, sqlmock.Sqlmock, *draftSpy) {
	t.Helper()
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.ExpectationsWereMet(); err != nil {
			t.Error(err)
		}
		m.ExpectClose()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	svc := &fakeMPDev{drafts: []wxopen.TemplateDraft{{DraftID: 0, CreateTime: 55, SourceMiniprogramAppID: "source", UserVersion: "original"}, {DraftID: 1, CreateTime: 55, SourceMiniprogramAppID: "hidden"}, {DraftID: 2, CreateTime: 55}}}
	spy := &draftSpy{fakeMPDev: svc}
	reg := draftRegistry{fakeRegistry: &fakeRegistry{initialized: true, authorizers: &fakeAuthorizers{profiles: []*authorizer.Profile{
		{AppID: "target", AccountType: 2, AuthStatus: authorizer.AuthStatusAuthorized},
		{AppID: "revoked", AccountType: 2, AuthStatus: authorizer.AuthStatusUnauthorized},
	}}}, svc: spy}
	h := adminapi.New(adminapi.Deps{Registry: reg, TemplatePolicies: mpdev.NewTemplateProjectRepository(db, idgen.New(cache.NewLocal(), 1, 1)), Logger: slog.Default()}).TenantAuthorizers()
	r := gin.New()
	r.GET("/:appid/drafts", func(c *gin.Context) { h.TemplateDrafts(c, 7) })
	r.POST("/:appid/submit", func(c *gin.Context) { h.ImportAndCommit(c, 7, nil, recheck) })
	return r, m, spy
}

func projectRows() *sqlmock.Rows {
	return sqlmock.NewRows(strings.Fields("key id name visibility count tid tenant sources"))
}

func importRows() *sqlmock.Rows {
	return sqlmock.NewRows(strings.Fields("id draft_id draft_created_at template_type project_id user_version source_appid baseline wechat_confirmed template_id created_at"))
}

func expectDraftProject(m sqlmock.Sqlmock) {
	m.ExpectQuery("FROM template_project p").WithArgs(3).WillReturnRows(projectRows().AddRow(3, 3, "shared", 1, 0, nil, nil, `["source"]`))
}

func expectBinding(m sqlmock.Sqlmock, project int64) {
	m.ExpectQuery("FROM template_project_assignment a JOIN").WithArgs(99).WillReturnRows(projectRows().AddRow(99, project, "shared", 1, 0, nil, nil, `["source"]`))
}

func TestWorkspaceDraftsFilter(t *testing.T) {
	r, m, _ := draftFixture(t, nil)
	m.ExpectQuery("FROM template_project p").WillReturnRows(projectRows().
		AddRow(3, 3, "public", 1, 0, nil, nil, `["source"]`).
		AddRow(4, 4, "private", 2, 0, 7, "private-customer", `["source"]`).
		AddRow(5, 5, "other", 2, 0, 8, "hidden-customer", `["hidden","source"]`))
	e := decode(t, do(r, "GET", "/target/drafts", ""))
	s := string(e.Data)
	if e.Code != 200 || strings.Count(s, "draft_id") != 1 || strings.Count(s, "project_id") != 2 || strings.Contains(s, "customer") || strings.Contains(s, "hidden") || !strings.Contains(s, `"shared":true`) || !strings.Contains(s, `"shared":false`) {
		t.Fatalf("%+v %s", e, s)
	}
}

func TestWorkspaceImportNew(t *testing.T) {
	for _, confirm := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "confirmed"}[confirm], func(t *testing.T) {
			r, m, svc := draftFixture(t, func(*gin.Context) bool { return true })
			expectDraftProject(m)
			m.ExpectQuery("FROM template_import WHERE draft_id").WithArgs(0, 55, 0).WillReturnRows(importRows())
			expectDraftProject(m)
			m.ExpectExec("INSERT INTO template_import").WithArgs(1, 0, 55, 0, 3, "original", "source", sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(1, 1))
			m.ExpectExec("UPDATE template_import SET wechat_confirmed").WillReturnResult(sqlmock.NewResult(0, 1))
			if confirm {
				svc.onAdd = func(context.Context) error {
					var id int64
					svc.templates = []wxopen.Template{{TemplateID: 99, DraftID: &id, SourceMiniprogramAppID: "source"}}
					return nil
				}
				m.ExpectBegin()
				m.ExpectQuery("FROM template_import WHERE id=").WillReturnRows(importRows().AddRow(1, 0, 55, 0, 3, "original", "source", "[]", 1, nil, time.Now()))
				m.ExpectQuery("SELECT id FROM template_project WHERE id=.* FOR UPDATE").WithArgs(3).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(3))
				expectDraftProject(m)
				m.ExpectQuery("SELECT project_id FROM template_project_assignment").WillReturnRows(sqlmock.NewRows([]string{"project_id"}))
				m.ExpectExec("INSERT INTO template_project_assignment").WithArgs(1, 99, 3).WillReturnResult(sqlmock.NewResult(1, 1))
				m.ExpectExec("UPDATE template_import SET template_id").WillReturnResult(sqlmock.NewResult(0, 1))
				m.ExpectCommit()
				expectBinding(m, 3)
			}
			e := decode(t, do(r, "POST", "/target/submit", draftBody))
			if e.Code != 200 || svc.addCalls != 1 {
				t.Fatalf("%+v adds=%d", e, svc.addCalls)
			}
			if !confirm {
				if !strings.Contains(string(e.Data), "pending") || svc.lastCommit.UserVersion != "" {
					t.Fatalf("pending %s %+v", e.Data, svc.lastCommit)
				}
			} else if !strings.Contains(string(e.Data), `"version_id":"1"`) || !strings.Contains(string(e.Data), `"status":"committed"`) || svc.lastCommit.TemplateID != 99 || svc.lastCommit.UserVersion != "edited" || svc.lastCommit.ExtJSON != `{"ext":{"n":42},"extAppid":"target"}` {
				t.Fatalf("commit %s %+v", e.Data, svc.lastCommit)
			}
		})
	}
}

func TestWorkspaceImportExisting(t *testing.T) {
	for _, tc := range []struct {
		name    string
		project int64
		err     error
		status  string
	}{
		{"rejected", 3, &wxopen.APIError{ErrCode: 85013, ErrMsg: "invalid"}, "commit_failed"},
		{"moved", 4, nil, ""},
		{"transport", 3, context.DeadlineExceeded, "unknown"},
		{"token timeout", 3, errors.Join(mpdev.ErrCommitNotSent, context.DeadlineExceeded), "commit_failed"},
		{"token rejected", 3, errors.Join(mpdev.ErrCommitNotSent, &wxopen.APIError{ErrCode: 40001, ErrMsg: "secret details"}), "commit_failed"},
		{"busy", 3, errors.Join(mpdev.ErrCommitNotSent, mpdev.ErrVersionBusy), "commit_failed"},
		{"unrecorded", 3, mpdev.ErrCommitSave, "unrecorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, m, svc := draftFixture(t, func(*gin.Context) bool { return true })
			svc.commitErr = tc.err
			svc.drafts = nil
			expectDraftProject(m)
			m.ExpectQuery("FROM template_import WHERE draft_id").WithArgs(0, 55, 0).WillReturnRows(importRows().AddRow(1, 0, 55, 0, 3, "original", "source", "[]", 1, 99, time.Now()))
			expectBinding(m, tc.project)
			e := decode(t, do(r, "POST", "/target/submit", draftBody))
			if svc.addCalls != 0 || strings.Contains(string(e.Data), "secret details") {
				t.Fatalf("%+v", e)
			}
			if errors.Is(tc.err, mpdev.ErrVersionBusy) && !strings.Contains(string(e.Data), mpdev.ErrVersionBusy.Error()) {
				t.Fatalf("缺少版本锁提示 %s", e.Data)
			}
			if tc.status == "" {
				if e.Code == 200 || svc.lastCommit.UserVersion != "" {
					t.Fatalf("reused moved template %+v", e)
				}
			} else if !strings.Contains(string(e.Data), `"status":"`+tc.status+`"`) || !strings.Contains(string(e.Data), `"template_id":"99"`) {
				t.Fatalf("%+v %s", e, e.Data)
			}
		})
	}
}

func TestWorkspaceImportRejectsInvalidInput(t *testing.T) {
	r, m, svc := draftFixture(t, nil)
	for _, body := range []string{strings.Replace(draftBody, "edited", "   ", 1), strings.Replace(draftBody, "{\\\"extAppid", "[\\\"extAppid", 1)} {
		if e := decode(t, do(r, "POST", "/target/submit", body)); e.Code != 400 {
			t.Fatalf("%+v", e)
		}
	}
	expectDraftProject(m)
	m.ExpectQuery("FROM template_import WHERE draft_id").WillReturnRows(importRows())
	e := decode(t, do(r, "POST", "/target/submit", strings.Replace(draftBody, `"draft_id":"0"`, `"draft_id":"1"`, 1)))
	if e.Code == 200 || svc.addCalls != 0 || svc.lastCommit.UserVersion != "" {
		t.Fatalf("%+v", e)
	}
}

func TestWorkspaceImportStopsAfterPermissionRevocation(t *testing.T) {
	r, m, svc := draftFixture(t, func(c *gin.Context) bool { httpx.ErrorS(c, httpx.SubForbidden, "权限已变更"); return false })
	expectDraftProject(m)
	m.ExpectQuery("FROM template_import WHERE draft_id").WillReturnRows(importRows().AddRow(1, 0, 55, 0, 3, "original", "source", "[]", 1, 99, time.Now()))
	e := decode(t, do(r, "POST", "/target/submit", draftBody))
	if e.Code != 403 || svc.addCalls != 0 || svc.lastCommit.UserVersion != "" {
		t.Fatalf("%+v", e)
	}
}

func TestWorkspaceImportConcurrentAndUnknown(t *testing.T) {
	for _, tc := range []string{"concurrent", "timeout"} {
		t.Run(tc, func(t *testing.T) {
			r, m, svc := draftFixture(t, nil)
			expectDraftProject(m)
			m.ExpectQuery("FROM template_import WHERE draft_id").WillReturnRows(importRows())
			expectDraftProject(m)
			insert := m.ExpectExec("INSERT INTO template_import")
			wantAdds := 0
			if tc == "concurrent" {
				insert.WillReturnError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry '0' for key 'uk_template_import_draft'"})
				m.ExpectQuery("FROM template_import WHERE draft_id").WillReturnRows(importRows().AddRow(1, 0, 55, 0, 3, "original", "source", "[]", 0, nil, time.Now()))
			} else {
				insert.WillReturnResult(sqlmock.NewResult(1, 1))
				svc.addErr = context.DeadlineExceeded
				wantAdds = 1
			}
			e := decode(t, do(r, "POST", "/target/submit", draftBody))
			if e.Code != 200 || !strings.Contains(string(e.Data), "pending") || svc.addCalls != wantAdds || svc.lastCommit.UserVersion != "" {
				t.Fatalf("%+v", e)
			}
		})
	}
}

func TestWorkspaceDraftsRejectRevokedTarget(t *testing.T) {
	r, _, svc := draftFixture(t, nil)
	for _, e := range []envelope{
		decode(t, do(r, "GET", "/revoked/drafts", "")),
		decode(t, do(r, "POST", "/revoked/submit", draftBody)),
	} {
		if e.SubCode != httpx.SubNeedReauth || svc.draftCalls != 0 || svc.addCalls != 0 {
			t.Errorf("response=%+v drafts=%d adds=%d", e, svc.draftCalls, svc.addCalls)
		}
	}
}

func TestWorkspaceImportStorageLimits(t *testing.T) {
	r, m, svc := draftFixture(t, func(*gin.Context) bool { return true })
	version, desc := strings.Repeat("版", 64), strings.Repeat("新", 512)
	padding := strings.Repeat("x", 65535-len(`{"extAppid":"target","x":"中"}`))
	body := func(v, d, p string) string {
		return fmt.Sprintf(`{"draft_id":"0","draft_created_at":55,"project_id":"3","user_version":" %s ","user_desc":"%s","ext_json":"{\"x\":\"中%s\"}"}`, v, d, p)
	}
	for _, tc := range []struct{ input, message string }{
		{body(version+"a", desc, padding), "版本号不能超过 64 个字符"},
		{body(version, desc+"a", padding), "版本说明不能超过 512 个字符"},
		{body(version, desc, padding+"a"), "扩展配置含目标 AppID 不能超过 65535 字节"},
	} {
		e := decode(t, do(r, "POST", "/target/submit", tc.input))
		if e.Code != 400 || e.Message != tc.message || svc.draftCalls != 0 || svc.addCalls != 0 {
			t.Errorf("want %s, got %+v", tc.message, e)
		}
	}
	expectDraftProject(m)
	m.ExpectQuery("FROM template_import WHERE draft_id").WithArgs(0, 55, 0).WillReturnRows(importRows().AddRow(1, 0, 55, 0, 3, "original", "source", "[]", 1, 99, time.Now()))
	expectBinding(m, 3)
	e := decode(t, do(r, "POST", "/target/submit", body(version, desc, padding)))
	if e.Code != 200 || svc.lastCommit.UserVersion != version || svc.lastCommit.UserDesc != desc || len(svc.lastCommit.ExtJSON) != 65535 {
		t.Fatalf("boundary: %+v", e)
	}
}

func TestWorkspaceScopeChangesDuringImport(t *testing.T) {
	for _, step := range []string{"before_add", "before_binding"} {
		t.Run(step, func(t *testing.T) {
			r, m, svc := draftFixture(t, func(*gin.Context) bool { t.Fatal("must not submit"); return false })
			expectDraftProject(m)
			m.ExpectQuery("FROM template_import WHERE draft_id").WillReturnRows(importRows())
			if step == "before_binding" {
				expectDraftProject(m)
				m.ExpectExec("INSERT INTO template_import").WillReturnResult(sqlmock.NewResult(1, 1))
				svc.onAdd = func(context.Context) error {
					var id int64
					svc.templates = []wxopen.Template{{TemplateID: 99, DraftID: &id, SourceMiniprogramAppID: "source"}}
					return nil
				}
				m.ExpectExec("UPDATE template_import SET wechat_confirmed").WillReturnResult(sqlmock.NewResult(0, 1))
				m.ExpectBegin()
				m.ExpectQuery("FROM template_import WHERE id=").WillReturnRows(importRows().AddRow(1, 0, 55, 0, 3, "original", "source", "[]", 1, nil, time.Now()))
				m.ExpectQuery("SELECT id FROM template_project WHERE id=.* FOR UPDATE").WithArgs(3).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(3))
			}
			m.ExpectQuery("FROM template_project p").WithArgs(3).WillReturnRows(projectRows().AddRow(3, 3, "shared", 2, 0, 7, "tenant", `["source"]`))
			if step == "before_binding" {
				m.ExpectRollback()
			}
			e := decode(t, do(r, "POST", "/target/submit", draftBody))
			if step == "before_add" && (e.Code != 409 || svc.addCalls != 0) {
				t.Fatal(e)
			}
			if step == "before_binding" && (!strings.Contains(string(e.Data), "pending") || svc.addCalls != 1) {
				t.Fatal(e)
			}
		})
	}
}
