package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/dispatch"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type workspaceMCPFake struct {
	*matrixAuthorizers
	adminapi.MPDevService
	endpoint bool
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
	out := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(out)
	c.Request = httptest.NewRequest("POST", "/tenant-confirm", strings.NewReader(`{"decision":"approve"}`))
	c.Params = gin.Params{{Key: "tid", Value: "1"}, {Key: "ticket", Value: "ticket"}}
	c.Set(userKey, &account.Account{ID: 99})
	c.Set("tenant.membership", &tenant.Membership{Tenant: tenant.Tenant{ID: 1}, Role: scopes.role})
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
		got, err := a.executeMCPWorkspace(c, tc.name, json.RawMessage(tc.input))
		data, _ := json.Marshal(got)
		if err != nil || biz.calls+scopes.invites != before+1 || strings.Contains(string(data), "sensitive") || strings.Contains(string(data), "13800138000") || out.Body.Len() != 0 || c.Param("appid") != "" {
			t.Fatalf("%s got %s err %v calls %d", tc.name, data, err, biz.calls)
		}
	}
	if _, ok := c.Get("mcp.dispatch_secret"); ok {
		t.Fatal("existing dispatch leaked a secret")
	}
	biz.endpoint = false
	receipt, err := a.executeMCPWorkspace(c, "update_dispatch_config", json.RawMessage(`{"appid":"wx","url":"https://example.com","enabled":false}`))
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
		if _, err := a.executeMCPWorkspace(c, tc.name, json.RawMessage(tc.input)); err == nil || biz.calls != 0 || scopes.invites != 1 {
			t.Fatalf("accepted %s %v", tc.name, err)
		}
	}
	scopes.role, scopes.assigned = tenantperm.RoleUser, true
	if _, err := a.executeMCPWorkspace(c, "refresh_authorizer_profile", json.RawMessage(`{"appid":"wx"}`)); !errors.Is(err, tenant.ErrForbidden) || biz.calls != 0 {
		t.Fatal(err)
	}
	a.deps.Management = auditOnly{scopes.scopeData}
	if _, err := a.executeMCPWorkspace(c, "submit_mp_audit", json.RawMessage(`{"appid":"wx","version_id":"12","auto_release":true}`)); err == nil || biz.calls != 0 {
		t.Fatal("missing release permission")
	}
	scopes.role = tenantperm.RoleOwner
	biz.onPolicies = func() { scopes.owner = 2 }
	if _, err := a.executeMCPWorkspace(c, "commit_mp_code", json.RawMessage(`{"appid":"wx","template_id":"42","user_version":"v2"}`)); err == nil || biz.calls != 0 {
		t.Fatal("ownership changed")
	}
}
