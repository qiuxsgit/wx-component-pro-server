package adminapi

import (
	"crypto/rand"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/gfs"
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
	}
	if c.ShouldBindJSON(&input) != nil || (input.ConsoleURL == nil && input.PlatformName == nil && input.IconFileID == nil && input.WechatName == nil && input.WechatGuide == nil && input.WechatQRCodeFileID == nil) {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供要更新的官网设置")
		return
	}
	if input.IconFileID != nil && *input.IconFileID != "" {
		origin, err := a.validateSiteImage(c, *input.IconFileID, input.UploadTicket, "icon")
		if err != nil {
			publicSiteGFSError(c, err)
			return
		}
		input.IconOrigin = origin
	}
	if input.WechatQRCodeFileID != nil && *input.WechatQRCodeFileID != "" {
		origin, err := a.validateSiteImage(c, *input.WechatQRCodeFileID, input.WechatTicket, "wechat_qrcode")
		if err != nil {
			publicSiteGFSError(c, err)
			return
		}
		input.WechatQRCodeOrigin = origin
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
		"icon_changed":   input.IconFileID != nil,
		"wechat_changed": input.WechatName != nil || input.WechatGuide != nil || input.WechatQRCodeFileID != nil,
	})
	a.getPublicSite(c)
}

const publicImageTicketTTL = 15 * time.Minute

var errPublicImageTicket = errors.New("图片上传凭证已失效，请重新上传")

func (a *API) publicSiteUploadToken(c *gin.Context) {
	ctx := c.Request.Context()
	client, err := a.d.Settings.GFSConfig(ctx)
	if err != nil {
		publicSiteGFSError(c, err)
		return
	}
	ticket := rand.Text()
	purpose := c.DefaultQuery("purpose", "icon")
	format := c.DefaultQuery("format", "png")
	var policy gfs.UploadResponse
	switch {
	case purpose == "icon" && format == "png":
		policy = client.IconUploadPolicy(ticket)
	case purpose == "wechat_qrcode" && (format == "png" || format == "jpeg"):
		policy = client.WechatUploadPolicy(ticket, format)
	default:
		httpx.ErrorL(c, http.StatusBadRequest, "图片用途或格式无效")
		return
	}
	if err := a.d.MC.Set(ctx, siteTicketKey(c, purpose, ticket), client.Origin(), publicImageTicketTTL); err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "签发图片上传凭证失败", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, struct {
		gfs.UploadResponse
		Ticket string `json:"upload_ticket"`
	}{policy, ticket})
}

func (a *API) validateSiteImage(c *gin.Context, fileID, ticket, purpose string) (string, error) {
	id, err := strconv.ParseInt(fileID, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != fileID || ticket == "" || len(ticket) > 64 {
		if purpose == "wechat_qrcode" {
			return "", gfs.ErrInvalidQRCode
		}
		return "", gfs.ErrInvalidIcon
	}
	ctx := c.Request.Context()
	client, err := a.d.Settings.GFSConfig(ctx)
	if err != nil {
		return "", err
	}
	origin, found, err := a.d.MC.Get(ctx, siteTicketKey(c, purpose, ticket))
	if err != nil {
		return "", err
	}
	if !found || origin != client.Origin() {
		return "", errPublicImageTicket
	}
	if purpose == "wechat_qrcode" {
		return origin, client.ValidateWechatQRCode(ctx, id, ticket)
	}
	return origin, client.ValidateIcon(ctx, id, ticket)
}

func siteTicketKey(c *gin.Context, purpose, ticket string) string {
	return "wxcp:gfs:site-" + purpose + ":" + strconv.FormatInt(adminsession.UserID(c), 10) + ":" + ticket
}

func publicSiteGFSError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gfs.ErrNotConfigured), errors.Is(err, gfs.ErrUnavailable):
		httpx.ErrorL(c, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, errPublicImageTicket):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, gfs.ErrInvalidIcon), errors.Is(err, gfs.ErrInvalidQRCode):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "官网图片操作失败", err)
	}
}
