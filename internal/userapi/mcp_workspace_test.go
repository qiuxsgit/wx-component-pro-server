package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type workspaceMCPFake struct {
	*matrixAuthorizers
	adminapi.MPDevService
	endpoint  bool
	commitErr error
}

func (s *workspaceMCPFake) MPDev(context.Context) (adminapi.MPDevService, error) { return s, nil }
func (s *workspaceMCPFake) Endpoints() adminapi.EndpointService                  { return s }
func (s *workspaceMCPFake) SaveForTenant(_ context.Context, tid int64, app, url string, enabled bool) (*dispatch.SaveResult, error) {
	if tid != 1 || app != "wx" || url != "https://example.com" || enabled {
		panic("unexpected config")
	}
	s.calls++
	return &dispatch.SaveResult{Created: !s.endpoint, Secret: "human-only", Endpoint: &dispatch.Endpoint{AuthorizerAppID: app, Secret: "sensitive", URL: url, Enabled: enabled}}, nil
}
func (s *workspaceMCPFake) Commit(_ context.Context, app string, in mpdev.CommitInput) (*mpversion.Version, error) {
	if app != "wx" || in.TemplateID != 42 || in.ExtJSON != `{"extAppid":"wx"}` {
		return nil, errors.New("invalid upload")
	}
	s.calls++
	if s.commitErr != nil {
		return nil, s.commitErr
	}
	return &mpversion.Version{ID: 12, TemplateID: 42, UserVersion: in.UserVersion, ExtJSON: "sensitive"}, nil
}

func (s *workspaceMCPFake) SetAutoRelease(_ context.Context, app string, id, audit int64, enabled bool) (*mpversion.Version, error) {
	if app != "wx" || id != 12 || audit != 13 || !enabled {
		panic("mismatched version")
	}
	s.calls++
	return &mpversion.Version{ID: id, AuditID: audit, AutoRelease: enabled, ExtJSON: "sensitive"}, nil
}
func (s *workspaceMCPFake) Release(ctx context.Context, app string, id, audit int64) (*mpversion.Version, error) {
	return s.SetAutoRelease(ctx, app, id, audit, true)
}
func (s *workspaceMCPFake) Revert(_ context.Context, app, version string) error {
	if app != "wx" || version != "1.0" {
		panic("mismatched revert")
	}
	s.calls++
	return nil
}

type workspaceMCPMembers struct {
	*scopeData
	invites int
}

func (m *workspaceMCPMembers) Invite(_ context.Context, tid, uid int64, phone string, r tenantperm.Role) (*tenant.Invitation, error) {
	if tid != 1 || uid != 99 || r != tenantperm.RoleUser || phone != "13800138000" {
		panic("unexpected invitation")
	}
	m.invites++
	return &tenant.Invitation{ID: 42, Phone: phone, Role: r}, nil
}

func TestMCPWorkspaceActions(t *testing.T) {
	scopes := &workspaceMCPMembers{scopeData: &scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1}}
	biz := &workspaceMCPFake{matrixAuthorizers: &matrixAuthorizers{}, endpoint: true}
	biz.MPDevService = &matrixMP{calls: &biz.calls}
	admin := adminapi.New(adminapi.Deps{Registry: biz, Logger: slog.Default()})
	a := New(Deps{Management: scopes, Ownership: scopes, TemplatePolicies: biz, Authorizers: admin.TenantAuthorizers(), AuthFlow: &claimBusiness{syncProfile: func(app string) error {
		if app != "wx" {
			t.Fatal(app)
		}
		biz.calls++
		return nil
	}}})
	direct := projectmcp.PendingAction{Actor: project.Actor{TenantID: 1, UserID: 99}, AppID: "wx", Tool: "commit_mp_code", Arguments: json.RawMessage(`{"appid":"wx","template_id":"42","user_version":"v2","ext_json":"{\"extAppid\":\"forged\"}"}`)}
	result, err := a.RunMiniApp(t.Context(), direct, "request")
	encoded, _ := json.Marshal(result)
	if err != nil || !strings.Contains(string(encoded), `"version_id":"12"`) || strings.Contains(string(encoded), "sensitive") {
		t.Fatal(err, string(encoded))
	}
	direct.Tool = "release_mp_version"
	if _, err = a.RunMiniApp(t.Context(), direct, "request"); !errors.Is(err, tenant.ErrForbidden) {
		t.Fatal("direct release")
	}
	out := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(out)
	c.Request = httptest.NewRequest("POST", "/tenant-confirm", strings.NewReader(`{"decision":"approve"}`))
	c.Params = gin.Params{{Key: "tid", Value: "1"}, {Key: "ticket", Value: "ticket"}}
	c.Set(userKey, &account.Account{ID: 99})
	c.Set("tenant.membership", &tenant.Membership{Tenant: tenant.Tenant{ID: 1}, Role: scopes.role})
	execute := func(c *gin.Context, name string, raw json.RawMessage) (any, error) {
		var in struct {
			AppID string `json:"appid"`
		}
		_ = json.Unmarshal(raw, &in)
		return a.executeWorkspaceAction(c, projectmcp.PendingAction{Actor: projectActor(c), AppID: in.AppID, Tool: name, Arguments: raw})
	}
	for _, tc := range []struct{ name, input string }{
		{"refresh_authorizer_profile", `{"appid":"wx"}`},
		{"update_dispatch_config", `{"appid":"wx","url":"https://example.com","enabled":false}`},
		{"commit_mp_code", `{"appid":"wx","template_id":"42","user_version":"v2"}`},
		{"submit_mp_audit", `{"appid":"wx","version_id":"12"}`},
		{"set_mp_auto_release", `{"appid":"wx","version_id":"12","audit_id":"13","auto_release":true}`},
		{"release_mp_version", `{"appid":"wx","version_id":"12","audit_id":"13"}`},
		{"revert_mp_version", `{"appid":"wx","app_version":"1.0"}`},
		{"invite_member", `{"phone":"13800138000","role":"user"}`},
	} {
		before := biz.calls + scopes.invites
		got, err := execute(c, tc.name, json.RawMessage(tc.input))
		data, _ := json.Marshal(got)
		if tc.name == "commit_mp_code" && (!strings.Contains(string(data), `"version_id":"12"`) || !strings.Contains(string(data), `"status":"committed"`)) {
			t.Fatalf("commit: %s %v", data, err)
		}
		if err != nil || biz.calls+scopes.invites != before+1 || strings.Contains(string(data), "sensitive") || strings.Contains(string(data), "13800138000") || out.Body.Len() != 0 || c.Param("appid") != "" {
			t.Fatalf("%s got %s err %v calls %d", tc.name, data, err, biz.calls)
		}
	}
	if _, ok := c.Get("mcp.dispatch_secret"); ok {
		t.Fatal("existing dispatch leaked a secret")
	}
	biz.endpoint = false
	receipt, err := execute(c, "update_dispatch_config", json.RawMessage(`{"appid":"wx","url":"https://example.com","enabled":false}`))
	b, _ := json.Marshal(receipt)
	if err != nil || c.GetString("mcp.dispatch_secret") != "human-only" || strings.Contains(string(b), "human-only") || out.Body.Len() != 0 {
		t.Fatalf("secret not isolated from receipt: %v", err)
	}
	biz.calls = 0
	for _, tc := range []struct{ name, input string }{
		{"POST /token/refresh", `{"appid":"wx"}`},
		{"update_dispatch_config", `{"appid":"wx","url":"https://example.com"}`},
		{"commit_mp_code", `{"appid":"wx","template_id":"43","user_version":"v2"}`},
		{"submit_mp_audit", `{"appid":"wx"}`},
		{"release_mp_version", `{"appid":"wx","audit_id":"13"}`},
		{"revert_mp_version", `{"appid":"wx"}`},
		{"invite_member", `{"phone":"13800138000","role":"owner"}`},
	} {
		if _, err := execute(c, tc.name, json.RawMessage(tc.input)); err == nil || biz.calls != 0 || scopes.invites != 1 {
			t.Fatalf("accepted %s %v", tc.name, err)
		}
	}
	scopes.role, scopes.assigned = tenantperm.RoleUser, true
	if _, err := execute(c, "refresh_authorizer_profile", json.RawMessage(`{"appid":"wx"}`)); !errors.Is(err, tenant.ErrForbidden) || biz.calls != 0 {
		t.Fatal(err)
	}
	a.deps.Management = auditOnly{scopes.scopeData}
	if _, err := execute(c, "submit_mp_audit", json.RawMessage(`{"appid":"wx","version_id":"12","auto_release":true}`)); err == nil || biz.calls != 0 {
		t.Fatal("missing release permission")
	}
	scopes.role = tenantperm.RoleOwner
	biz.onPolicies = func() { scopes.owner = 2 }
	if _, err := execute(c, "commit_mp_code", json.RawMessage(`{"appid":"wx","template_id":"42","user_version":"v2"}`)); err == nil || biz.calls != 0 {
		t.Fatal("ownership changed")
	}
}

type developerMembers struct{ *scopeData }

func (m developerMembers) Get(ctx context.Context, id int64) (*tenant.Tenant, error) {
	tn, err := m.scopeData.Get(ctx, id)
	tn.DeveloperMode = true
	return tn, err
}

func (s *workspaceMCPFake) AuthorizerRepo() adminapi.AuthorizerStore { return s }
func (s *workspaceMCPFake) GetProfile(context.Context, string) (*authorizer.Profile, error) {
	return &authorizer.Profile{AppID: "wx", AccountType: 2, AuthStatus: authorizer.AuthStatusAuthorized}, nil
}
func (s *workspaceMCPFake) Drafts(context.Context) ([]wxopen.TemplateDraft, error) {
	return []wxopen.TemplateDraft{{DraftID: 0, SourceMiniprogramAppID: "source", CreateTime: 55}}, nil
}
func (s *workspaceMCPFake) SubmitAudit(_ context.Context, app string, in mpdev.AuditInput) (*mpversion.Version, error) {
	if app != "wx" || in.VersionID != 12 {
		return nil, mpdev.ErrVersionChanged
	}
	s.calls++
	return &mpversion.Version{ID: 12, AuditID: 13, AutoRelease: in.AutoRelease, Stage: mpversion.StageAuditing}, nil
}

func TestMCPDraftToAudit(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	members := developerMembers{&scopeData{role: tenantperm.RoleOwner, status: tenant.StatusActive, owner: 1}}
	biz := &workspaceMCPFake{matrixAuthorizers: &matrixAuthorizers{}}
	store := mpdev.NewTemplateProjectRepository(db, nil)
	admin := adminapi.New(adminapi.Deps{Registry: biz, TemplatePolicies: store, Logger: slog.Default()})
	a := New(Deps{Management: members, Ownership: members, Projects: &project.Store{DB: db}, TemplatePolicies: store, Authorizers: admin.TenantAuthorizers()})
	action := projectmcp.PendingAction{Actor: project.Actor{TenantID: 1, UserID: 2}, AppID: "wx", Binding: "5", TokenID: 3, TokenVersion: 4}
	call := func(tool, args string) string {
		t.Helper()
		action.Tool, action.Arguments = tool, json.RawMessage(args)
		result, err := a.RunMiniApp(t.Context(), action, "request")
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(result)
		if strings.Contains(string(b), "sensitive") {
			t.Fatal(string(b))
		}
		return string(b)
	}
	rows := func(key int) *sqlmock.Rows {
		return sqlmock.NewRows(strings.Fields("key id name visibility count tid tenant sources")).AddRow(key, 3, "test", 1, 0, nil, nil, `["source"]`)
	}
	m.ExpectQuery("FROM template_project p").WillReturnRows(rows(3))
	if out := call("list_mp_drafts", `{"appid":"wx"}`); !strings.Contains(out, `"draft_id":"0"`) {
		t.Fatal(out)
	}
	expectImport := func() {
		m.ExpectQuery("FROM template_project p").WillReturnRows(rows(3))
		m.ExpectQuery("FROM template_import WHERE draft_id").WithArgs(0, 55, 0).WillReturnRows(sqlmock.NewRows(strings.Fields("id draft created type project version source baseline confirmed template at")).AddRow(1, 0, 55, 0, 3, "v2", "source", "[]", 1, 42, time.Now()))
	}
	const raw = `{"appid":"wx","draft_id":"0","draft_created_at":55,"project_id":"3","user_version":"v2"}`
	action.DraftScope = mpdev.NewDraftScope(mpdev.TemplateProject{ID: 3, Name: "test", Visibility: 2}, "source")
	expectImport()
	if out := call("import_and_commit_mp_code", raw); !strings.Contains(out, "conflict") || biz.calls != 0 {
		t.Fatal(out)
	}
	action.DraftScope = nil
	for _, commitErr := range []error{&wxopen.APIError{ErrCode: 85013, ErrMsg: "sensitive"}, nil} {
		biz.commitErr = commitErr
		expectImport()
		m.ExpectBegin()
		m.ExpectQuery("SELECT m.tenant_id,m.account_id").WillReturnRows(sqlmock.NewRows(strings.Fields("tid uid phone id name version")).AddRow(1, 2, "", 3, "test", 4))
		m.ExpectQuery("FROM mcp_function_grant").WillReturnRows(sqlmock.NewRows([]string{"id", "grant"}).AddRow(3, "mp.draft").AddRow(3, "mp.commit").AddRow(3, "mp.direct"))
		m.ExpectQuery("FROM mcp_project_grant").WillReturnRows(sqlmock.NewRows([]string{"id", "type", "key"}).AddRow(3, "authorizer", "wx"))
		m.ExpectCommit()
		m.ExpectQuery("SELECT m.tenant_id, m.account_id").WillReturnRows(sqlmock.NewRows(strings.Fields("tid uid phone role created")).AddRow(1, 2, "", 1, time.Now()))
		m.ExpectQuery("FROM tenant t WHERE").WillReturnRows(sqlmock.NewRows(strings.Fields("id name owner creator status created updated identifier remark dev")).AddRow(1, "test", 2, nil, 1, time.Now(), time.Now(), "", "", true))
		m.ExpectQuery("SELECT a.appid,a.nick_name").WillReturnRows(sqlmock.NewRows(strings.Fields("appid name kind status funcs service verified bound")).AddRow("wx", "App", 2, 1, "[18]", false, true, time.UnixMicro(5)))
		m.ExpectQuery("FROM template_project_assignment a JOIN").WillReturnRows(rows(42))
		out := call("import_and_commit_mp_code", raw)
		if !strings.Contains(out, `"template_id":"42"`) {
			t.Fatal(out)
		}
		if commitErr != nil {
			if !strings.Contains(out, `"completed":false`) || !strings.Contains(out, "commit_failed") || strings.Contains(out, "version_id") {
				t.Fatal(out)
			}
		} else if !strings.Contains(out, `"version_id":"12"`) {
			t.Fatal(out)
		}
	}
	if out := call("submit_mp_audit", `{"appid":"wx","version_id":"12","auto_release":true}`); !strings.Contains(out, `"audit_id":"13"`) || !strings.Contains(out, `"auto_release":true`) {
		t.Fatal(out)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
