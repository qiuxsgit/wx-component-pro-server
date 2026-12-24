package adminapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

func caseResponse(c *gin.Context, item platformsetting.SiteCase, client *filestorage.Service) gin.H {
	ref := func(image platformsetting.SiteImage) gin.H {
		var url *string
		if client != nil {
			url = image.URL(c.Request.Context(), client)
		}
		return gin.H{"file_id": image.FileID, "url": url}
	}
	screenshots := make([]gin.H, 0, len(item.Screenshots))
	for _, image := range item.Screenshots {
		screenshots = append(screenshots, ref(image))
	}
	var qrcode gin.H
	if item.QRCode.FileID != "" {
		qrcode = ref(item.QRCode)
	}
	return gin.H{
		"id": strconv.FormatInt(item.ID, 10), "name": item.Name, "label": item.Label,
		"description": item.Description, "published": item.Published, "screenshots": screenshots, "qrcode": qrcode,
	}
}

func publicCaseError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, platformsetting.ErrInvalid):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, platformsetting.ErrCaseNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, err.Error())
	case errors.Is(err, platformsetting.ErrCaseOrder):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "客户案例操作失败", err)
	}
}

func (a *API) listPublicCases(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ctx := c.Request.Context()
	records, err := a.d.Settings.ListCases(ctx, false)
	if err != nil {
		publicCaseError(c, err)
		return
	}
	items := make([]gin.H, 0, len(records))
	if len(records) > 0 {
		client, err := a.d.Settings.Storage(ctx)
		if err != nil && !errors.Is(err, filestorage.ErrNotConfigured) {
			storageError(c, err)
			return
		}
		for _, item := range records {
			items = append(items, caseResponse(c, item, client))
		}
	}
	httpx.OK(c, gin.H{"items": items})
}

type caseUpload struct {
	FileID string `json:"file_id" binding:"required"`
	Ticket string `json:"upload_ticket"`
}

func (a *API) savePublicCase(c *gin.Context) {
	var item platformsetting.SiteCase
	if c.Request.Method == http.MethodPut {
		id, ok := positiveParam(c, "id")
		if !ok {
			return
		}
		item.ID = id
	}
	var input struct {
		Name        string       `json:"name" binding:"required"`
		Label       string       `json:"label"`
		Description string       `json:"description" binding:"required"`
		Screenshots []caseUpload `json:"screenshots" binding:"required,min=1,dive"`
		QRCode      *caseUpload  `json:"qrcode"`
	}
	if c.ShouldBindJSON(&input) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请填写案例名称、简介并上传至少一张截图")
		return
	}
	ctx := c.Request.Context()
	client, configErr := a.d.Settings.Storage(ctx)
	bind := func(upload caseUpload, purpose string) (platformsetting.SiteImage, error) {
		image := platformsetting.SiteImage{FileID: upload.FileID}
		if upload.Ticket == "" {
			return image, nil // 事务中核对当前记录已绑定的图片。
		}
		if configErr != nil {
			return image, configErr
		}
		err := validateSiteImage(c, client, upload.FileID, upload.Ticket, purpose)
		image.Verified = err == nil
		return image, err
	}
	item.Name, item.Label, item.Description = input.Name, input.Label, input.Description
	for _, shot := range input.Screenshots {
		image, err := bind(shot, "case_screenshot")
		if err != nil {
			storageError(c, err)
			return
		}
		item.Screenshots = append(item.Screenshots, image)
	}
	if input.QRCode != nil {
		image, err := bind(*input.QRCode, "case_qrcode")
		if err != nil {
			storageError(c, err)
			return
		}
		item.QRCode = image
	}
	if err := a.d.Settings.SaveCase(ctx, &item); err != nil {
		publicCaseError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"case_id": strconv.FormatInt(item.ID, 10), "screenshot_count": len(item.Screenshots)})
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, caseResponse(c, item, client))
}

func (a *API) publishPublicCase(c *gin.Context) {
	id, ok := positiveParam(c, "id")
	if !ok {
		return
	}
	var input struct {
		Published *bool `json:"published"`
	}
	if c.ShouldBindJSON(&input) != nil || input.Published == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请指定上架状态")
		return
	}
	if err := a.d.Settings.SetCasePublished(c.Request.Context(), id, *input.Published); err != nil {
		publicCaseError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"case_id": c.Param("id"), "published": *input.Published})
	httpx.NoData(c)
}

func (a *API) orderPublicCases(c *gin.Context) {
	var input struct {
		IDs []string `json:"ids"`
	}
	if c.ShouldBindJSON(&input) != nil || input.IDs == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请提交所有案例的展示顺序")
		return
	}
	ids := make([]int64, 0, len(input.IDs))
	for _, raw := range input.IDs {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
			httpx.ErrorL(c, http.StatusBadRequest, "案例 ID 无效")
			return
		}
		ids = append(ids, id)
	}
	if err := a.d.Settings.OrderCases(c.Request.Context(), ids); err != nil {
		publicCaseError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"ids": input.IDs})
	httpx.NoData(c)
}
