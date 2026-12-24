package userapi

import (
	"net/http"
	"regexp"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"github.com/gin-gonic/gin"
)

// Only issue temporary object policies. The storage credentials stay on this server.
var assetPath = regexp.MustCompile(`^wxcp-draft-assets/[1-9][0-9]*/\{\{uuid\}\}\.(jpg|png)$`)

func (a *API) oaStorage(c *gin.Context) {
	var in struct {
		oaScope
		Origin, Path, Use string
		FileID            int64 `json:"FileID,string"`
	}
	if !a.readOARequest(c, &in) {
		return
	}
	if a.deps.OA.GFS == nil {
		httpx.ErrorL(c, 503, "存储未配置")
		return
	}
	client, err := a.deps.OA.GFS(c.Request.Context())
	if err != nil {
		httpx.ErrorL(c, 503, "文件服务不可用")
		return
	}
	if in.Origin != "" && in.Origin != client.Origin() {
		fail(c, tenant.ErrForbidden)
		return
	}
	if in.Path == "" && in.FileID == 0 && in.Use == "" {
		httpx.OK(c, gin.H{"origin": client.Origin()})
		return
	}
	tenantID, ok := positiveID(in.TenantID)
	if !ok || in.Binding == "" || in.AppID == "" {
		fail(c, tenant.ErrForbidden)
		return
	}
	if _, err := a.oaBinding(c.Request.Context(), tenantID, in.AppID, in.Binding); err != nil {
		fail(c, err)
		return
	}
	switch {
	case in.Origin != "" && in.FileID > 0 && in.Path == "" && (in.Use == "preview" || in.Use == "wechat"):
		address, err := client.DraftURL(c.Request.Context(), tenantID, in.FileID, in.Use == "wechat")
		if err != nil {
			httpx.ErrorL(c, 503, "读取文件地址失败")
			return
		}
		httpx.OK(c, gin.H{"url": address})
	case in.Origin != "" && in.FileID == 0 && in.Use == "" && assetPath.MatchString(in.Path) && strings.HasPrefix(in.Path, "wxcp-draft-assets/"+in.TenantID+"/"):
		httpx.OK(c, client.UploadPolicy(in.Path))
	default:
		httpx.ErrorL(c, http.StatusBadRequest, "无效的文件请求")
	}
}

func (a *API) oaAudit(c *gin.Context) {
	var in struct {
		oaSessionRequest
		Action    string
		Detail    map[string]any
		Code      int
		RequestID string
	}
	if !a.readOARequestLimit(c, &in, 64<<10) {
		return
	}
	if in.Binding == "" || !strings.HasPrefix(in.Action, "oa.") || len(in.Action) > 80 || len(in.RequestID) > 64 || a.deps.Oplog == nil {
		fail(c, tenant.ErrForbidden)
		return
	}
	if _, err := a.resolveOAOperator(c, in.oaSessionRequest); err != nil {
		fail(c, err)
		return
	}
	tid := tenantID(c)
	rec := oplog.Record{CreatedAt: time.Now(), Actor: tenantActor(currentUser(c)), Target: oplog.Target{TenantID: &tid, AppID: in.AppID}, Action: in.Action, Detail: in.Detail, RequestID: in.RequestID, IP: c.ClientIP()}
	if in.Code >= 200 && in.Code < 300 {
		rec.Result = oplog.ResultSuccess
	} else {
		rec.ErrorCode = in.Code
	}
	if err := a.deps.Oplog.Append(c.Request.Context(), rec); err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{})
}
