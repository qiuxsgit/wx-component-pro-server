package userapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	oa "gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialmenu"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialreply"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const officialContentPath = "/tenants/:tid/authorizers/:appid/content"

type contentAction func(*gin.Context, oa.Scope) (any, error)
type contentRegister func(method, path string, permission tenantperm.Key, audit string, handle contentAction)

type contentPageItem struct {
	MediaID         string                   `json:"media_id,omitempty"`
	ArticleID       string                   `json:"article_id,omitempty"`
	Name            string                   `json:"name,omitempty"`
	Update          int64                    `json:"update_time,omitempty"`
	ViewURL         string                   `json:"view_url,omitempty"`
	Articles        []wxopen.OfficialArticle `json:"articles,omitempty"`
	PlatformDraftID int64                    `json:"platform_draft_id,string,omitempty"`
}

func (a *legacyAPI) registerOfficialContent(g *gin.RouterGroup) {
	svc := a.OfficialContent
	if svc == nil {
		return
	}
	register := func(method, path string, permission tenantperm.Key, audit string, handle contentAction) {
		a.reg(g, method, officialContentPath+path, permission, audit, func(c *gin.Context) {
			if method != "GET" && c.GetHeader("X-Workspace-Request") != "1" {
				contentError(c, oa.InputError("请在工作台内操作"))
				return
			}
			scope := oa.Scope{TenantID: tenantID(c), AppID: c.Param("appid")}
			scope.Recheck = func(ctx context.Context) error { return a.checkOwnership(ctx, scope.AppID, scope.TenantID) }
			if path != "/capabilities" {
				if _, err := svc.Capabilities(c.Request.Context(), scope.AppID); err != nil {
					contentError(c, err)
					return
				}
			}
			data, err := handle(c, scope)
			if err != nil {
				contentError(c, err)
				return
			}
			if !c.Writer.Written() {
				httpx.OK(c, data)
			}
		})
	}
	read := func(path string, handle contentAction) { register("GET", path, PermMember, "", handle) }
	write := func(method, path, audit string, handle contentAction) {
		register(method, path, tenantperm.OfficialContentManage, audit, handle)
	}
	read("/capabilities", func(c *gin.Context, scope oa.Scope) (any, error) {
		caps, err := svc.Capabilities(c.Request.Context(), scope.AppID)
		return struct {
			oa.Capabilities
			AI oa.Capability `json:"ai"`
		}{caps, a.aiCapability(c.Request.Context())}, err
	})
	a.registerPlatformDrafts(register)
	a.registerOfficialImages(register)
	type listContent func(context.Context, string, int, int) (wxopen.OfficialPage, error)
	list := func(c *gin.Context, scope oa.Scope, fetch listContent) (gin.H, error) {
		offset, count := contentPagination(c)
		page, err := fetch(c.Request.Context(), scope.AppID, offset, count)
		if err != nil {
			return nil, err
		}
		kind := c.Query("type")
		items := make([]contentPageItem, 0, len(page.Items))
		for _, item := range page.Items {
			for _, article := range item.Content.Articles {
				delete(article, "content")
			}
			view := ""
			if kind != "" && kind != "news" {
				view = materialFileURL(c, kind, item.MediaID)
			}
			items = append(items, contentPageItem{MediaID: item.MediaID, ArticleID: item.ArticleID, Name: item.Name,
				Update: item.Update, ViewURL: view, Articles: item.Content.Articles})
		}
		return gin.H{"items": items, "total": page.Total}, nil
	}
	read("/materials", func(c *gin.Context, scope oa.Scope) (any, error) {
		return list(c, scope, func(ctx context.Context, appID string, offset, count int) (wxopen.OfficialPage, error) {
			return svc.ListMaterials(ctx, appID, c.Query("type"), offset, count)
		})
	})
	read("/materials/detail", func(c *gin.Context, scope oa.Scope) (any, error) {
		kind, id := c.Query("type"), c.Query("media_id")
		item, err := svc.GetMaterial(c.Request.Context(), scope.AppID, kind, id)
		out := gin.H{"media_id": id, "title": item.Title, "description": item.Description, "articles": item.Articles}
		if kind != "news" {
			out["view_url"] = materialFileURL(c, kind, id)
		}
		return out, err
	})
	read("/materials/file", func(c *gin.Context, scope oa.Scope) (any, error) {
		body, contentType, err := svc.ReadMaterialFile(c.Request.Context(), scope.AppID, c.Query("type"), c.Query("media_id"))
		if err != nil {
			return nil, err
		}
		c.Header("Content-Type", contentType)
		c.Header("X-Content-Type-Options", "nosniff")
		http.ServeContent(c.Writer, c.Request, "", time.Time{}, bytes.NewReader(body))
		return nil, nil
	})
	upload := func(inline bool) contentAction {
		return func(c *gin.Context, scope oa.Scope) (any, error) {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 11<<20)
			if err := c.Request.ParseMultipartForm(1 << 20); err != nil {
				return nil, oa.InputError("请选择符合大小要求的文件")
			}
			defer c.Request.MultipartForm.RemoveAll() //nolint:errcheck // Best-effort removal of multipart temporary files.
			file, header, err := c.Request.FormFile("file")
			if err != nil {
				return nil, oa.InputError("请选择要上传的文件")
			}
			defer file.Close() //nolint:errcheck // The upload is only read.
			kind := c.PostForm("type")
			if inline {
				kind = "image"
			}
			data, err := svc.UploadMaterial(c.Request.Context(), scope, oa.MaterialUpload{
				Kind: kind, Name: header.Filename, Size: header.Size, File: file,
				Title: c.PostForm("title"), Description: c.PostForm("description"),
			}, inline)
			if inline {
				return gin.H{"url": data.URL}, err
			}
			return gin.H{"media_id": data.MediaID, "view_url": materialFileURL(c, kind, data.MediaID)}, err
		}
	}
	write("POST", "/materials", "oa.material.upload", upload(false))
	write("POST", "/article-images", "oa.article.image.upload", upload(true))
	write("DELETE", "/materials", "oa.material.delete", func(c *gin.Context, scope oa.Scope) (any, error) {
		return nil, svc.DeleteMaterial(c.Request.Context(), scope, c.Query("type"), c.Query("media_id"))
	})
	read("/drafts", func(c *gin.Context, scope oa.Scope) (any, error) {
		data, err := list(c, scope, svc.ListDrafts)
		if err != nil {
			return nil, err
		}
		items, _ := data["items"].([]contentPageItem)
		for i, item := range items {
			id, err := svc.PlatformDraftLink(c.Request.Context(), scope, item.MediaID)
			if err != nil {
				return nil, err
			}
			items[i].PlatformDraftID = id
		}
		return data, nil
	})
	read("/drafts/detail", func(c *gin.Context, scope oa.Scope) (any, error) {
		result, err := svc.GetDraft(c.Request.Context(), scope.AppID, c.Query("media_id"))
		if err != nil {
			return result, err
		}
		result.PlatformDraftID, err = svc.PlatformDraftLink(c.Request.Context(), scope, result.MediaID)
		return result, err
	})
	write("POST", "/drafts", "oa.draft.create", func(c *gin.Context, scope oa.Scope) (any, error) {
		var input oa.DraftInput
		if err := bindContent(c, &input); err != nil {
			return nil, err
		}
		return svc.CreateDraft(c.Request.Context(), scope, input)
	})
	write("PATCH", "/drafts", "oa.draft.update", func(c *gin.Context, scope oa.Scope) (any, error) {
		var input oa.DraftUpdate
		if err := bindContent(c, &input); err != nil {
			return nil, err
		}
		return svc.UpdateDraft(c.Request.Context(), scope, input)
	})
	write("DELETE", "/drafts", "oa.draft.delete", func(c *gin.Context, scope oa.Scope) (any, error) {
		return nil, svc.DeleteDraft(c.Request.Context(), scope, c.Query("media_id"), c.Query("revision"))
	})
	register("POST", "/publish-jobs", tenantperm.OfficialPublish, "oa.publish.submit", func(c *gin.Context, scope oa.Scope) (any, error) {
		var input struct {
			MediaID  string `json:"media_id"`
			Revision string `json:"revision"`
		}
		if err := bindContent(c, &input); err != nil {
			return nil, err
		}
		job, err := svc.SubmitPublish(c.Request.Context(), scope, input.MediaID, input.Revision)
		detail := map[string]any{"media_id": input.MediaID}
		if err == nil {
			detail["job_id"], detail["status"] = strconv.FormatInt(job.ID, 10), job.Status
		}
		oplog.SetDetail(c, detail)
		return job, err
	})
	read("/publish-jobs", func(c *gin.Context, scope oa.Scope) (any, error) {
		offset, limit := contentPagination(c)
		items, total, err := svc.ListPublishJobs(c.Request.Context(), scope, offset, limit)
		return gin.H{"items": items, "total": total}, err
	})
	type jobAction func(context.Context, oa.Scope, int64) (oa.PublishJob, error)
	job := func(run jobAction) contentAction {
		return func(c *gin.Context, scope oa.Scope) (any, error) {
			id, ok := positiveID(c.Param("job_id"))
			if !ok {
				return nil, oa.ErrNotFound
			}
			result, err := run(c.Request.Context(), scope, id)
			if c.Request.Method != "GET" {
				detail := map[string]any{"job_id": strconv.FormatInt(id, 10)}
				if err == nil {
					detail["status"], detail["media_id"] = result.Status, result.MediaID
				}
				oplog.SetDetail(c, detail)
			}
			return result, err
		}
	}
	read("/publish-jobs/:job_id", job(svc.GetPublishJob))
	register("POST", "/publish-jobs/:job_id/refresh", PermMember, "oa.publish.refresh", job(svc.RefreshPublishJob))
	resolveJob := job(svc.ResolvePublishJob)
	register("POST", "/publish-jobs/:job_id/resolve", tenantperm.OfficialPublish, "oa.publish.resolve", func(c *gin.Context, scope oa.Scope) (any, error) {
		if c.Request.ContentLength == 0 {
			return resolveJob(c, scope)
		}
		var input struct {
			ArticleID string `json:"article_id"`
		}
		if err := bindContent(c, &input); err != nil {
			return nil, err
		}
		if input.ArticleID == "" {
			return resolveJob(c, scope)
		}
		return job(func(ctx context.Context, scope oa.Scope, id int64) (oa.PublishJob, error) {
			return svc.ConfirmPlatformPublish(ctx, scope, id, input.ArticleID)
		})(c, scope)
	})
	register("POST", "/publish-block/resolve", tenantperm.OfficialPublish, "oa.publish.block.resolve", func(c *gin.Context, scope oa.Scope) (any, error) {
		var input struct {
			MediaID string `json:"media_id"`
		}
		if err := bindContent(c, &input); err != nil {
			return nil, err
		}
		oplog.SetDetail(c, map[string]any{"media_id": input.MediaID})
		return nil, svc.ResolvePublishBlock(c.Request.Context(), scope, input.MediaID)
	})
	read("/published", func(c *gin.Context, scope oa.Scope) (any, error) { return list(c, scope, svc.ListPublished) })
	read("/published/detail", func(c *gin.Context, scope oa.Scope) (any, error) {
		id := c.Query("article_id")
		item, err := svc.GetPublished(c.Request.Context(), scope.AppID, id)
		return gin.H{"article_id": id, "articles": item.Articles}, err
	})
}

func contentPagination(c *gin.Context) (int, int) {
	offset, _ := strconv.Atoi(c.Query("offset"))
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit < 1 || limit > 20 {
		limit = 20
	}
	return max(0, offset), limit
}

func bindContent(c *gin.Context, input any) error {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2<<20)
	if err := c.ShouldBindJSON(input); err != nil {
		return oa.InputError("内容格式无效或过长")
	}
	return nil
}

func materialFileURL(c *gin.Context, kind, id string) string {
	query := url.Values{"type": {kind}, "media_id": {id}}
	return "/api/v1/tenants/" + c.Param("tid") + "/authorizers/" + url.PathEscape(c.Param("appid")) + "/content/materials/file?" + query.Encode()
}

func contentError(c *gin.Context, err error) {
	var input oa.InputError
	var wechat *wxopen.APIError
	switch {
	case errors.As(err, &input):
		httpx.ErrorL(c, http.StatusBadRequest, input.Error())
	case errors.Is(err, oa.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, "记录不存在")
	case errors.Is(err, gfs.ErrNotConfigured):
		httpx.ErrorL(c, http.StatusServiceUnavailable, "图片存储尚未配置，请联系管理员")
	case errors.Is(err, gfs.ErrObjectUnavailable):
		httpx.ErrorL(c, http.StatusServiceUnavailable, "图片存储暂不可用，请稍后重试")
	case errors.Is(err, authorizer.ErrNeedReauth), errors.Is(err, oa.ErrReauthorize), errors.Is(err, oa.ErrPermission), errors.Is(err, oa.ErrAccountType):
		httpx.ErrorL(c, http.StatusForbidden, err.Error())
	case errors.Is(err, oa.ErrRevision), errors.Is(err, oa.ErrDraftBusy), errors.Is(err, oa.ErrPublishResolve), errors.Is(err, oa.ErrPublishRace), errors.Is(err, oa.ErrManagedDraft):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, tenant.ErrForbidden), errors.Is(err, tenant.ErrNotFound), errors.Is(err, errTenantDisabled), errors.Is(err, tenant.ErrNotMember):
		fail(c, err)
	case errors.As(err, &wechat):
		if wxopen.IsTokenInvalid(err) || wechat.ErrCode == 48001 || wechat.ErrCode == 48004 || wechat.ErrCode == 61007 || wechat.ErrCode == 45028 {
			httpx.ErrorL(c, http.StatusForbidden, "微信未授予对应能力，请检查公众号权限或重新授权")
			return
		}
		if wechat.ErrCode == 40007 || wechat.ErrCode == 65201 || wechat.ErrCode == 53600 {
			httpx.ErrorS(c, httpx.SubNotFound, "微信中的记录已不存在，请刷新")
			return
		}
		httpx.ErrorL(c, http.StatusBadGateway, fmt.Sprintf("微信操作失败（%d）：%s", wechat.ErrCode, wechat.ErrMsg))
	default:
		httpx.Fail(c, http.StatusInternalServerError, "暂时无法读取或保存公众号内容，请稍后重试", err)
	}
}

// Keep pre-migration contract fixtures out of the service binary.
type legacyAPI struct {
	*API
	OfficialContent *oa.Service
	OfficialReply   *officialreply.Repository
	OfficialMenu    *officialmenu.Service
	OfficialImages  oa.ImageJobs
}

func (a *legacyAPI) register(g *gin.RouterGroup) {
	a.Register(g)
	protected := g.Group("", a.requireUser, a.renewCookie)
	a.registerOfficialContent(protected)
	a.registerOfficialMenu(protected)
	a.registerOfficialReply(protected)
}
func (a *API) aiCapability(ctx context.Context) oa.Capability {
	if a.deps.OfficialAIAvailable == nil {
		return oa.Capability{Reason: "not_configured"}
	}
	available, err := a.deps.OfficialAIAvailable(ctx)
	if err != nil || !available {
		return oa.Capability{Reason: "not_configured"}
	}
	return oa.Capability{Available: true}
}
