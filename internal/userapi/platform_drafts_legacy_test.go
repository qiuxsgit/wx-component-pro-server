package userapi

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	oa "gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *legacyAPI) registerPlatformDrafts(register contentRegister) {
	service := a.OfficialContent
	const root = "/platform-drafts"
	write := func(method, path, audit string, run contentAction) {
		register(method, path, tenantperm.OfficialContentManage, audit, run)
	}
	register("GET", root, PermMember, "", func(c *gin.Context, scope oa.Scope) (any, error) {
		offset, limit := contentPagination(c)
		items, total, err := service.ListPlatformDrafts(c.Request.Context(), scope, offset, limit)
		return gin.H{"items": items, "total": total}, err
	})
	register("GET", root+"/:id", PermMember, "", platformDraftAction(service.GetPlatformDraft))
	type input struct {
		Revision string               `json:"revision"`
		Articles []oa.PlatformArticle `json:"articles"`
	}
	write("POST", root, "oa.platform_draft.create", func(c *gin.Context, scope oa.Scope) (any, error) {
		var body input
		if err := bindContent(c, &body); err != nil {
			return nil, err
		}
		return service.CreatePlatformDraft(c.Request.Context(), scope, body.Articles)
	})
	write("PATCH", root+"/:id", "oa.platform_draft.update", func(c *gin.Context, scope oa.Scope) (any, error) {
		id, ok := positiveID(c.Param("id"))
		if !ok {
			return nil, oa.ErrNotFound
		}
		var body input
		if err := bindContent(c, &body); err != nil {
			return nil, err
		}
		return service.UpdatePlatformDraft(c.Request.Context(), scope, id, body.Revision, body.Articles)
	})
	write("POST", root+"/:id/copy", "oa.platform_draft.copy", func(c *gin.Context, scope oa.Scope) (any, error) {
		id, ok := positiveID(c.Param("id"))
		if !ok {
			return nil, oa.ErrNotFound
		}
		var body struct {
			ArticleIDs []string `json:"article_ids"`
		}
		if err := bindContent(c, &body); err != nil {
			return nil, err
		}
		return service.CopyPlatformDraft(c.Request.Context(), scope, id, body.ArticleIDs)
	})
	write("POST", root+"/import-wechat", "oa.platform_draft.import", func(c *gin.Context, scope oa.Scope) (any, error) {
		var body struct {
			MediaID  string `json:"media_id"`
			Revision string `json:"revision"`
			Indices  []int  `json:"indices"`
		}
		if err := bindContent(c, &body); err != nil {
			return nil, err
		}
		return service.ImportPlatformDraft(c.Request.Context(), scope, body.MediaID, body.Revision, body.Indices)
	})
	write("POST", root+"/:id/push", "oa.platform_draft.push", func(c *gin.Context, scope oa.Scope) (any, error) {
		id, ok := positiveID(c.Param("id"))
		if !ok {
			return nil, oa.ErrNotFound
		}
		var body struct {
			Revision string `json:"revision"`
			ForceNew bool   `json:"force_new"`
		}
		if err := bindContent(c, &body); err != nil {
			return nil, err
		}
		return service.PushPlatformDraft(c.Request.Context(), scope, id, body.Revision, body.ForceNew)
	})
	write("POST", root+"/:id/push/resolve", "oa.platform_draft.push.resolve", func(c *gin.Context, scope oa.Scope) (any, error) {
		id, ok := positiveID(c.Param("id"))
		if !ok {
			return nil, oa.ErrNotFound
		}
		var body struct {
			MediaID string `json:"media_id"`
		}
		if err := bindContent(c, &body); err != nil {
			return nil, err
		}
		return service.ResolvePlatformPush(c.Request.Context(), scope, id, body.MediaID)
	})
	register("POST", root+"/:id/publish", tenantperm.OfficialPublish, "oa.platform_draft.publish", func(c *gin.Context, scope oa.Scope) (any, error) {
		id, ok := positiveID(c.Param("id"))
		if !ok {
			return nil, oa.ErrNotFound
		}
		var body struct {
			Revision string `json:"revision"`
		}
		if err := bindContent(c, &body); err != nil {
			return nil, err
		}
		return service.SubmitPlatformPublish(c.Request.Context(), scope, id, body.Revision)
	})
	write("POST", "/draft-assets", "oa.draft_asset.upload", func(c *gin.Context, scope oa.Scope) (any, error) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, oa.MaxDraftAssetBytes+(1<<20))
		if err := c.Request.ParseMultipartForm(1 << 20); err != nil {
			return nil, oa.InputError("请选择有效的图片文件")
		}
		defer c.Request.MultipartForm.RemoveAll() //nolint:errcheck // Best-effort cleanup.
		file, header, err := c.Request.FormFile("file")
		if err != nil {
			return nil, oa.InputError("请选择要上传的图片")
		}
		defer file.Close() //nolint:errcheck // The file is only read.
		if header.Size > oa.MaxDraftAssetBytes {
			return nil, oa.InputError("图片不能超过 10 MB")
		}
		data, err := io.ReadAll(file)
		if err != nil {
			return nil, fmt.Errorf("read draft asset: %w", err)
		}
		return service.UploadDraftAsset(c.Request.Context(), scope, header.Filename, data)
	})
	register("GET", "/draft-assets/:id", PermMember, "", func(c *gin.Context, scope oa.Scope) (any, error) {
		id, ok := positiveID(c.Param("id"))
		if !ok {
			return nil, oa.ErrNotFound
		}
		data, contentType, err := service.ReadDraftAsset(c.Request.Context(), scope, id)
		if err != nil {
			return nil, err
		}
		c.Header("Content-Type", contentType)
		c.Header("Cache-Control", "private, no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		http.ServeContent(c.Writer, c.Request, "", time.Time{}, bytes.NewReader(data))
		return nil, nil
	})
}

func platformDraftAction(run func(context.Context, oa.Scope, int64) (oa.PlatformDraft, error)) contentAction {
	return func(c *gin.Context, scope oa.Scope) (any, error) {
		id, ok := positiveID(c.Param("id"))
		if !ok {
			return nil, oa.ErrNotFound
		}
		return run(c.Request.Context(), scope, id)
	}
}
