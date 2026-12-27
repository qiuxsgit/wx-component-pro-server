package userapi

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

type filingAccess struct {
	*scopeData
	adminapi.Registry
	adminapi.MPFilingService
	ClaimStore
	manage, view, remove, revoked bool
	cleanErr                      error
	deleted                       int64
	ownership                     string
	creations                     int
}

func (f *filingAccess) HasPermission(_ context.Context, _ int64, _ tenantperm.Role, k tenantperm.Key) (bool, error) {
	switch k {
	case tenantperm.MPFilingManage:
		return f.manage, nil
	case tenantperm.MPMaterialView:
		return f.view, nil
	case tenantperm.MPMaterialDelete:
		return f.remove, nil
	}
	return false, nil
}
func (f *filingAccess) MPFiling(context.Context) (adminapi.MPFilingService, error) { return f, nil }
func (f *filingAccess) ScopeFor(_ context.Context, s mpfiling.Scope) (mpfiling.Scope, error) {
	if f.revoked || s.Platform || s.Actor != 9007199254740993 || s.TenantID != 1 || s.UpdatedBy == "" || strings.Contains(s.UpdatedBy, phone) {
		return s, mpfiling.ErrScope
	}
	s.Ownership = f.ownership
	s.Manage, s.View, s.Delete = f.manage, f.view, f.remove && f.view && f.role != tenantperm.RoleUser
	return s, nil
}
func (*filingAccess) UnbindOwnership(context.Context, string, int64) (authorizer.OwnershipChange, error) {
	return authorizer.OwnershipChange{}, authorizer.ErrFilingActive
}
func (*filingAccess) Refresh(_ context.Context, s mpfiling.Scope) (mpfiling.Overview, error) {
	return mpfiling.Overview{Manage: s.Manage, View: s.View}, nil
}
func (f *filingAccess) SaveDraft(_ context.Context, s mpfiling.Scope, in mpfiling.DraftInput) (mpfiling.Draft, error) {
	if in.ID == "" && in.Revision == 0 {
		f.creations++
		return mpfiling.Draft{ID: "42", Revision: 1}, nil
	}
	if s.AppID != "wx" || !s.Manage || in.Revision != 2 {
		return mpfiling.Draft{}, mpfiling.ErrConflict
	}
	return mpfiling.Draft{ID: in.ID, Revision: 3}, nil
}
func (*filingAccess) DeleteDraft(_ context.Context, s mpfiling.Scope, id, rev int64) error {
	if id != 9007199254740993 || rev != 3 {
		return mpfiling.ErrConflict
	}
	return nil
}
func (*filingAccess) Action(context.Context, mpfiling.Scope, mpfiling.ActionInput) (mpfiling.Progress, error) {
	return mpfiling.Progress{}, mpfiling.ErrUnknown
}
func (*filingAccess) PrepareMaterial(_ context.Context, s mpfiling.Scope, in mpfiling.MaterialInput) (filestorage.Form, error) {
	if in.ID != "9007199254740993" || in.Revision != 2 {
		return filestorage.Form{}, mpfiling.ErrConflict
	}
	return filestorage.Form{Ticket: "private-ticket"}, nil
}
func (*filingAccess) BindMaterial(_ context.Context, s mpfiling.Scope, in mpfiling.MaterialInput) (mpfiling.Material, error) {
	if in.ID != "9007199254740993" || in.Revision != 2 || in.Ticket != "private-ticket" || in.Slot != "license" {
		return mpfiling.Material{}, mpfiling.ErrMaterial
	}
	return mpfiling.Material{Category: "file"}, mpfiling.ErrConflict
}
func (*filingAccess) ListMaterials(_ context.Context, s mpfiling.Scope, f mpfiling.MaterialFilter) ([]mpfiling.Material, int, error) {
	if s.AppID != "" || f.Page != 2 || f.PageSize != 5 || f.Category != "file" || f.Purpose != "license" || f.Query != "demo" || f.SubjectID != "6" || f.PersonID != "9" {
		return nil, 0, mpfiling.ErrMaterial
	}
	return []mpfiling.Material{{ID: "9007199254740993", State: "deleting"}}, 6, nil
}
func (*filingAccess) GetMaterial(_ context.Context, s mpfiling.Scope, id int64) (mpfiling.Material, error) {
	return mpfiling.Material{URL: "private-preview"}, nil
}
func (*filingAccess) MaterialImpact(_ context.Context, s mpfiling.Scope, id int64) (mpfiling.Material, error) {
	return mpfiling.Material{Applications: []string{"impacted"}}, nil
}
func (f *filingAccess) DeleteMaterial(_ context.Context, s mpfiling.Scope, id int64) error {
	f.deleted = id
	return f.cleanErr
}

func TestFilingRoutes(t *testing.T) {
	f := newFixture(t)
	svc := &filingAccess{scopeData: &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}}
	f.router = gin.New()
	admin := adminapi.New(adminapi.Deps{Registry: svc})
	New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: svc, Ownership: svc, Claims: svc, Authorizers: admin.TenantAuthorizers(), Oplog: f.logs}).Register(f.router.Group("/api/v1"))
	sid := f.loginSMS(t)
	const root = "/tenants/1/authorizers/wx/filing"
	const lib = "/tenants/1/filing-materials"
	check := func(method, path, body string, code int, want string) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.AddCookie(sid)
		req.Header.Set("X-Workspace-Request", "1")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, req)
		var e response
		if json.Unmarshal(w.Body.Bytes(), &e) != nil || w.Code != 200 || e.Code != code || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body.String())
		}
	}
	check("GET", root, "", 200, `"manage":false`)
	check("POST", root+"/refresh", "{}", 200, `"manage":false`)
	check("POST", root+"/draft", "{}", 403, "")
	svc.manage = true
	svc.ownership = "100"
	check("GET", root, "", 200, `"ownership":"100"`)
	svc.owner = 2
	check("POST", root+"/draft", `{"kind":"auth","step":1,"ownership":"100"}`, 404, "")
	svc.owner, svc.ownership = 1, "200"
	check("POST", root+"/draft", `{"kind":"auth","step":1,"ownership":"100"}`, 409, "归属")
	check("POST", root+"/draft", `{"kind":"auth","step":1}`, 409, "归属")
	if svc.creations != 0 {
		t.Fatal("stale page reached draft creation")
	}
	check("POST", root+"/refresh", "{}", 200, `"ownership":"200"`)
	check("POST", root+"/draft", `{"kind":"auth","step":1,"ownership":"200"}`, 200, `"id":"42"`)
	if e, _ := f.request(t, "POST", root+"/upload-token", "{}", sid); e.Code != 400 {
		t.Fatal(e)
	}
	check("POST", root+"/draft", `{"id":9007199254740993,"revision":2}`, 400, "")
	check("POST", root+"/draft", `{"id":"9007199254740993","revision":2}`, 200, `"id":"9007199254740993"`)
	check("POST", root+"/draft", `{"id":"7","revision":1}`, 409, "重新加载")
	check("POST", root+"/upload-token", `{"slot":"license","id":"9007199254740993","revision":2,"name":"private-name"}`, 200, "private-ticket")
	check("POST", root+"/upload-confirm", `{"slot":"license","id":"9007199254740993","revision":2,"ticket":"private-ticket","key":"private-key"}`, 409, "已入库")
	check("POST", root+"/actions", `{"id":"7","revision":2,"action":"resolve","confirm":true,"evidence":"not_received"}`, 403, "")
	check("POST", root+"/actions", `{"id":"7","revision":2,"action":"submit"}`, 409, "切勿重复提交")
	check("DELETE", root+"/draft/9007199254740993?revision=3", "", 200, "")
	check("GET", lib+"/7", "", 403, "")
	svc.manage, svc.view = false, true
	check("GET", lib+"?page=2&page_size=5&category=file&purpose=license&q=demo&subject_id=6&person_id=9", "", 200, `"total":6`)
	check("GET", lib+"?page_size=101", "", 400, "")
	check("GET", lib+"/7", "", 200, "private-preview")
	check("GET", "/tenants/2/filing-materials/7", "", 404, "")
	check("POST", root+"/draft", "{}", 403, "")
	svc.revoked = true
	check("GET", lib+"/7", "", 403, "")
	svc.revoked = false
	svc.remove = true
	check("DELETE", lib+"/7", "", 403, "")
	if svc.deleted != 0 {
		t.Fatal("ordinary user reached delete")
	}
	svc.role = tenantperm.RoleAdmin
	if e, _ := f.request(t, "DELETE", lib+"/7", "", sid); e.Code != 400 {
		t.Fatal(e)
	}
	check("GET", lib+"/7?impact=1", "", 200, "impacted")
	svc.cleanErr = mpfiling.ErrCleanupDeferred
	check("DELETE", lib+"/7", "", 409, "一分钟后重试")
	svc.cleanErr = mpfiling.ErrCleanup
	check("DELETE", lib+"/7", "", 409, "待清理")
	svc.cleanErr = nil
	check("DELETE", lib+"/9007199254740993", "", 200, "")
	if svc.deleted != 9007199254740993 {
		t.Fatal(svc.deleted)
	}
	svc.role = tenantperm.RoleOwner
	check("DELETE", "/tenants/1/authorizers/wx/ownership", "", 409, "认证与备案")
	records, err := json.Marshal(f.logs.rows)
	if err != nil || strings.Contains(string(records), "private-") || strings.Contains(string(records), phone) || !strings.Contains(string(records), "mp.material.delete") {
		t.Fatal("audit omitted or contained sensitive values")
	}
	f.accounts.row.SessionVersion++
	check("GET", lib+"/7", "", 401, "")
}

func TestFilingClaimHidesExistingWorkspaceProgress(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/api/v1/tenants/2/authorizers/claim", nil)
	fail(c, authorizer.ErrFilingActive)
	var e response
	if json.Unmarshal(w.Body.Bytes(), &e) != nil || e.SubCode != 40907 || strings.Contains(w.Body.String(), "备案") {
		t.Fatal(w.Body.String())
	}
}
