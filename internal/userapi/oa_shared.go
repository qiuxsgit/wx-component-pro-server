package userapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"github.com/gin-gonic/gin"
)

// OA has already verified the user and business asset. Recheck the current
// account binding and derive all object paths here, never from the caller.
func (a *API) oaStorage(c *gin.Context) {
	var in struct {
		oaScope
		Use    string `json:"use"`
		FileID int64  `json:"file_id,string"`
		Actor  string `json:"actor_id"`
		filestorage.Request
		filestorage.Receipt
	}
	if !a.readOARequest(c, &in) {
		return
	}
	tid, ok := positiveID(in.TenantID)
	if !ok || in.Binding == "" || in.AppID == "" {
		fail(c, tenant.ErrForbidden)
		return
	}
	ctx := c.Request.Context()
	if _, err := a.oaBinding(ctx, tid, in.AppID, in.Binding); err != nil {
		fail(c, err)
		return
	}
	if a.deps.OA.Storage == nil {
		httpx.OK(c, gin.H{"error": "not_configured"})
		return
	}
	store, err := a.deps.OA.Storage(ctx)
	if err != nil {
		oaStorageError(c, err)
		return
	}
	dir := "wxcp-draft-assets/" + in.TenantID
	switch in.Use {
	case "preview", "fetch", "wechat":
		if in.FileID <= 0 {
			httpx.ErrorL(c, http.StatusBadRequest, "无效的文件标识")
			return
		}
		address, err := store.URL(ctx, in.FileID, dir, filestorage.ReadUse(in.Use))
		if err != nil {
			oaStorageError(c, err)
			return
		}
		httpx.OK(c, gin.H{"url": address})
	case "prepare", "confirm":
		if _, ok := positiveID(in.Actor); !ok {
			fail(c, tenant.ErrForbidden)
			return
		}
		scope := filestorage.Scope{Owner: strings.Join([]string{"oa", in.TenantID, in.AppID, in.Binding, in.Actor}, ":"), Dir: dir, MaxBytes: 10 << 20, Formats: []string{"jpeg", "png"}}
		var out any
		if in.Use == "prepare" {
			out, err = store.Prepare(ctx, scope, in.Request)
		} else {
			out, err = store.Confirm(ctx, scope, in.Receipt)
		}
		if err != nil {
			oaStorageError(c, err)
			return
		}
		httpx.OK(c, out)
	default:
		httpx.ErrorL(c, http.StatusBadRequest, "无效的文件请求")
	}
}

func oaStorageError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, filestorage.ErrNotConfigured):
		httpx.OK(c, gin.H{"error": "not_configured"})
	case errors.Is(err, filestorage.ErrOrigin):
		httpx.OK(c, gin.H{"error": "origin"})
	case errors.Is(err, filestorage.ErrInvalid):
		httpx.OK(c, gin.H{"error": "invalid"})
	default:
		httpx.ErrorL(c, 503, "文件服务不可用")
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
	if !strings.HasPrefix(in.Action, "oa.") || len(in.Action) > 80 || len(in.RequestID) > 64 || a.deps.Oplog == nil {
		fail(c, tenant.ErrForbidden)
		return
	}
	resolve := a.resolveOAOperator
	if in.Action == "oa.topic.create" || in.Action == "oa.topic.update" || in.Action == "oa.workspace.denied" && in.Code >= 400 {
		if in.AppID != "" || in.Binding != "" || in.Capability != "" {
			fail(c, tenant.ErrForbidden)
			return
		}
		resolve = a.resolveOASession
	} else if in.Binding == "" {
		fail(c, tenant.ErrForbidden)
		return
	}
	if _, err := resolve(c, in.oaSessionRequest); err != nil {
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
