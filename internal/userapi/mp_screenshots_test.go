package userapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminapi"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

func TestScreenshotRoutes(t *testing.T) {
	f := newFixture(t)
	scope := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}
	q := &screenshotQueue{status: "pending"}
	biz := &matrixAuthorizers{mp: &matrixMP{MPDevService: mpdev.NewService(mpdev.Deps{Screenshots: q})}}
	admin := adminapi.New(adminapi.Deps{Registry: biz})
	a := New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: scope, Ownership: scope, Authorizers: admin.TenantAuthorizers(), Oplog: f.logs})
	protected := false
	f.router = gin.New()
	a.Register(f.router.Group("/api/v1", func(c *gin.Context) {
		if protected {
			c.Request.Header.Set("X-Workspace-Request", "1")
		}
	}))
	cookie := f.loginSMS(t)
	const path = "/tenants/1/authorizers/wx/versions/8/audits/9/screenshots"
	for _, suffix := range []string{"/ensure", "/1/retry"} {
		res, _ := f.request(t, "POST", path+suffix, "{}", cookie)
		if res.Code != 400 || q.reads != 0 {
			t.Fatalf("unguarded POST %s: %+v", suffix, res)
		}
	}
	protected = true
	q.tenantID = 2
	if res, _ := f.request(t, "POST", path+"/ensure", "{}", cookie); res.Code != 404 || q.ensures != 0 {
		t.Fatalf("task created for another workspace: %+v ensures=%d", res, q.ensures)
	}
	q.tenantID = 1
	for _, suffix := range []string{"", "/ensure", "/1/retry"} {
		method, body := "GET", ""
		if suffix != "" {
			method, body = "POST", "{}"
		}
		scope.assigned = false
		q.reads = 0
		res, _ := f.request(t, method, path+suffix, body, cookie)
		if res.Code != 404 || q.reads != 0 {
			t.Fatalf("unassigned %s: %+v", suffix, res)
		}
		scope.assigned = true
		if suffix == "/1/retry" {
			q.status = "failed"
		}
		res, _ = f.request(t, method, path+suffix, body, cookie)
		if res.Code != 200 || q.reads == 0 || !strings.Contains(string(res.Data), "pending") {
			t.Fatalf("read-only member %s: %+v", suffix, res)
		}
	}
	if n := len(f.logs.rows); n < 2 || f.logs.rows[n-1].Action != "mp.screenshot.retry" || q.ensures != 1 || q.retries != 1 {
		t.Fatalf("missing screenshot audit: %+v", f.logs.rows)
	}
}

type screenshotQueue struct {
	mpdev.ScreenshotRepository
	mpdev.ScreenshotFiles
	beforeSign, afterSign          func()
	signs, reads, ensures, retries int
	status                         string
	tenantID                       int64
}

func (q *screenshotQueue) ScreenshotStates(_ context.Context, key mpversion.ScreenshotKey) ([]mpversion.ScreenshotState, error) {
	q.reads++
	state := mpversion.ScreenshotState{ScreenshotJob: mpversion.ScreenshotJob{
		ScreenshotKey: key, ScreenshotBinding: mpversion.ScreenshotBinding{TenantID: q.tenantID, BoundAt: time.Unix(100, 0)},
		ID: 12, Position: 1, MediaID: "A",
	}, Status: q.status}
	if q.status == "pending" {
		state.ID = 0
	}
	if q.status == "ready" {
		state.FileID = 42
	}
	return []mpversion.ScreenshotState{state}, nil
}
func (q *screenshotQueue) Ensure(context.Context, mpversion.ScreenshotKey) error {
	q.ensures++
	return nil
}
func (q *screenshotQueue) RetryScreenshot(_ context.Context, job mpversion.ScreenshotJob) error {
	q.retries++
	q.status = "pending"
	return nil
}
func (q *screenshotQueue) CheckScreenshot(context.Context, mpversion.ScreenshotJob) error { return nil }
func (q *screenshotQueue) BrowserURLs(context.Context, int64, string) (string, string, error) {
	q.signs++
	if q.afterSign != nil {
		q.afterSign()
	}
	return "preview", "fetch", nil
}

func TestScreenshotMemberRevoked(t *testing.T) {
	for _, step := range []string{"before", "after", "disabled"} {
		t.Run(step, func(t *testing.T) {
			f := newFixture(t)
			scope := &scopeData{role: tenantperm.RoleUser, status: tenant.StatusActive, owner: 1, assigned: true}
			q := &screenshotQueue{status: "ready", tenantID: 1}
			wantSigns := 1
			switch step {
			case "before":
				q.beforeSign = func() { scope.assigned = false }
				wantSigns = 0
			case "after":
				q.afterSign = func() { scope.assigned = false }
			case "disabled":
				q.afterSign = func() { f.accounts.row.Status = account.StatusDisabled }
			}
			svc := mpdev.NewService(mpdev.Deps{Screenshots: q, ScreenshotFiles: func(context.Context) (mpdev.ScreenshotFiles, error) {
				if q.beforeSign != nil {
					q.beforeSign()
				}
				return q, nil
			}})
			biz := &matrixAuthorizers{mp: &matrixMP{MPDevService: svc}}
			admin := adminapi.New(adminapi.Deps{Registry: biz})
			f.router = gin.New()
			New(Deps{Accounts: f.accounts, SMS: f.codes, Sessions: usersession.NewStore(f.cache), Management: scope, Ownership: scope, Authorizers: admin.TenantAuthorizers()}).Register(f.router.Group("/api/v1"))
			res, _ := f.request(t, "GET", "/tenants/1/authorizers/wx/versions/8/audits/9/screenshots", "", f.loginSMS(t))
			if res.Code != 404 || q.signs != wantSigns || strings.Contains(string(res.Data), "preview") {
				t.Fatalf("%+v signs=%d", res, q.signs)
			}
		})
	}
}
