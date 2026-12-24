package adminapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

func (a *API) getPublicSite(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	value, err := a.d.Settings.Site(c.Request.Context())
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取官网设置失败", err)
		return
	}
	httpx.OK(c, value)
}

func (a *API) updatePublicSite(c *gin.Context) {
	var input struct {
		platformsetting.SiteUpdate
		UploadTicket string `json:"icon_upload_ticket"`
		WechatTicket string `json:"wechat_qrcode_upload_ticket"`
		PoliceTicket string `json:"police_icon_upload_ticket"`
	}
	if c.ShouldBindJSON(&input) != nil || (input.ConsoleURL == nil && input.PlatformName == nil && input.IconFileID == nil && input.WechatName == nil && input.WechatGuide == nil && input.WechatQRCodeFileID == nil && !input.HasFilingChange()) {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供要更新的官网设置")
		return
	}
	var client *filestorage.Service
	for _, image := range []struct {
		purpose, ticket string
		fileID          *string
	}{
		{"icon", input.UploadTicket, input.IconFileID},
		{"wechat_qrcode", input.WechatTicket, input.WechatQRCodeFileID},
		{"police_icon", input.PoliceTicket, input.PoliceIconFileID},
	} {
		if image.fileID == nil || *image.fileID == "" {
			continue
		}
		var err error
		if client == nil {
			client, err = a.d.Settings.Storage(c.Request.Context())
			if err != nil {
				storageError(c, err)
				return
			}
		}
		err = validateSiteImage(c, client, *image.fileID, image.ticket, image.purpose)
		if err != nil {
			storageError(c, err)
			return
		}
	}
	err := a.d.Settings.UpdateSite(c.Request.Context(), input.SiteUpdate)
	if errors.Is(err, platformsetting.ErrInvalidConsoleURL) || errors.Is(err, platformsetting.ErrInvalid) {
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "保存官网设置失败", err)
		return
	}
	oplog.SetDetail(c, map[string]any{
		"console_url_changed": input.ConsoleURL != nil, "platform_name_changed": input.PlatformName != nil,
		"filing_changed": input.HasFilingChange(),
		"icon_changed":   input.IconFileID != nil,
		"wechat_changed": input.WechatName != nil || input.WechatGuide != nil || input.WechatQRCodeFileID != nil,
	})
	a.getPublicSite(c)
}

var errPublicImageTicket = errors.New("图片上传凭证已失效，请重新上传")

func imageScope(c *gin.Context, purpose string) (filestorage.Scope, error) {
	scope := filestorage.Scope{Owner: "admin:" + strconv.FormatInt(adminsession.UserID(c), 10), MaxBytes: 512 * 1024, Formats: []string{"png", "jpeg"}}
	switch purpose {
	case "icon":
		scope.Dir = "wxcp-site-icons"
		scope.Formats = []string{"png"}
	case "wechat_qrcode":
		scope.Dir = "wxcp-site-wechat"
	case "police_icon":
		scope.Dir = "wxcp-site-police"
	case "case_screenshot":
		scope.Dir = "wxcp-site-case-screenshots"
		scope.Formats = append(scope.Formats, "webp")
	case "case_qrcode":
		scope.Dir = "wxcp-site-case-qrcode"
	default:
		return scope, filestorage.ErrInvalid
	}
	return scope, nil
}

func (a *API) publicSiteUploadToken(c *gin.Context) {
	var request filestorage.Request
	scope, err := imageScope(c, c.DefaultQuery("purpose", "icon"))
	if err != nil || c.ShouldBindJSON(&request) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供文件信息与有效用途")
		return
	}
	ctx := c.Request.Context()
	client, err := a.d.Settings.Storage(ctx)
	if err != nil {
		storageError(c, err)
		return
	}
	form, err := client.Prepare(ctx, scope, request)
	if err != nil {
		storageError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, form)
}

func (a *API) publicSiteUploadConfirm(c *gin.Context) {
	var result filestorage.Receipt
	scope, err := imageScope(c, c.DefaultQuery("purpose", "icon"))
	if err != nil || c.ShouldBindJSON(&result) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供上传回执和有效用途")
		return
	}
	ctx := c.Request.Context()
	client, err := a.d.Settings.Storage(ctx)
	if err != nil {
		storageError(c, err)
		return
	}
	file, err := client.Confirm(ctx, scope, result)
	if err != nil {
		storageError(c, err)
		return
	}
	httpx.OK(c, gin.H{"file_id": strconv.FormatInt(file.ID, 10)})
}

func validateSiteImage(c *gin.Context, client *filestorage.Service, fileID, ticket, purpose string) error {
	id, err := strconv.ParseInt(fileID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != fileID || ticket == "" {
		return filestorage.ErrInvalid
	}
	scope, err := imageScope(c, purpose)
	if err != nil {
		return err
	}
	if !client.Bound(c.Request.Context(), scope, ticket, id) {
		return errPublicImageTicket
	}
	return nil
}
