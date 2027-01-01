package adminapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpversion"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

const screenshotPath = "/versions/:id/audits/:audit_id/screenshots"

// 截图操作按成员可读权限授权；写审计使用独立动作，不能用发布或提审权限代替。
func (r AuthorizerRoute) AuditAction() string {
	switch r.Path {
	case screenshotPath + "/ensure":
		return "mp.screenshot.ensure"
	case screenshotPath + "/:position/retry":
		return "mp.screenshot.retry"
	}
	return ""
}

func (a *API) screenshotRoutes(member tenantperm.Key, recheck func(*gin.Context) bool) []AuthorizerRoute {
	handler := func(c *gin.Context) { a.mpScreenshots(c, member != "", recheck) }
	return []AuthorizerRoute{
		{http.MethodGet, screenshotPath, member, handler},
		{http.MethodPost, screenshotPath + "/ensure", member, handler},
		{http.MethodPost, screenshotPath + "/:position/retry", member, handler},
	}
}

func (a *API) screenshotAdmin(c *gin.Context) bool {
	id, err := c.Cookie(adminsession.CookieAdmin)
	return err == nil && a.d.AdminSession.StillActive(c.Request.Context(), id, a.d.Users, adminsession.UserID(c), adminsession.SessionVersion(c))
}

// 工作台的 :tid 已通过 userapi.scope，管理端无此参数。
func screenshotTenant(c *gin.Context) int64 {
	if c.Param("tid") == "" {
		return 0
	}
	tid, err := strconv.ParseInt(c.Param("tid"), 10, 64)
	if err != nil || tid <= 0 {
		return -1
	}
	return tid
}

func screenshotCounts(c *gin.Context, svc ScreenshotService, appID string, versions ...*mpversion.Version) map[int64]int {
	for _, v := range versions {
		if v != nil && v.AuditScreenshot != "" {
			return svc.ScreenshotCounts(c.Request.Context(), appID, screenshotTenant(c), versions)
		}
	}
	return nil
}

// 只接受路径定位。管理端写请求要求 JSON，工作台另要求现有的同源请求头。
func screenshotInput(c *gin.Context, member bool) bool {
	if c.Request.URL.RawQuery != "" {
		return false
	}
	if c.Request.Method == http.MethodGet {
		return c.Request.ContentLength == 0
	}
	if c.ContentType() != "application/json" || member && c.GetHeader("X-Workspace-Request") != "1" {
		return false
	}
	var body map[string]json.RawMessage
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1024))
	return decoder.Decode(&body) == nil && body != nil && len(body) == 0 && decoder.Decode(&body) == io.EOF
}

func (a *API) mpScreenshots(c *gin.Context, member bool, recheck func(*gin.Context) bool) {
	c.Header("Cache-Control", "no-store")
	svc, app, ok := a.mpService(c)
	if !ok {
		return
	}
	if !screenshotInput(c, member) {
		httpx.ErrorL(c, http.StatusBadRequest, "截图请求参数错误")
		return
	}
	id, ok := positiveParam(c, "id")
	if !ok {
		return
	}
	audit, ok := positiveParam(c, "audit_id")
	if !ok {
		return
	}
	req := mpdev.ScreenshotRequest{
		Key:      mpversion.ScreenshotKey{AppID: app, VersionID: id, AuditID: audit},
		TenantID: screenshotTenant(c),
		Visible:  func() bool { return recheck != nil && recheck(c) },
	}
	if c.Request.Method == http.MethodPost {
		if c.Param("position") == "" {
			req.Ensure = true
		} else {
			position, ok := positiveParam(c, "position")
			if !ok {
				return
			}
			req.RetryPosition = int(position)
		}
	}
	items, err := svc.AuditScreenshots(c.Request.Context(), req)
	switch {
	case err == nil:
		httpx.OK(c, gin.H{"items": items})
	case errors.Is(err, mpversion.ErrScreenshotStale):
		httpx.ErrorS(c, httpx.SubNotFound, "审核截图不存在")
	case errors.Is(err, mpdev.ErrScreenshotPosition):
		httpx.ErrorL(c, http.StatusBadRequest, "请选择获取失败的截图")
	case errors.Is(err, mpversion.ErrScreenshotCooldown):
		httpx.ErrorS(c, httpx.SubTooManyRequests, "请稍后再重试截图")
	default:
		httpx.Fail(c, http.StatusInternalServerError, "读取审核截图失败", err)
	}
}
