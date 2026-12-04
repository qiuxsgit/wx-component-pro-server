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
	}
	if c.ShouldBindJSON(&input) != nil || (input.ConsoleURL == nil && input.PlatformName == nil && input.IconFileID == nil) {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供要更新的官网设置")
		return
	}
	if input.IconFileID != nil && *input.IconFileID != "" {
		id, err := strconv.ParseInt(*input.IconFileID, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != *input.IconFileID {
			httpx.ErrorL(c, http.StatusBadRequest, "图标文件标识无效")
			return
		}
		origin, err := a.validatePublicSiteIcon(c, id, input.UploadTicket)
		if err != nil {
			publicSiteGFSError(c, err)
			return
		}
		input.IconOrigin = origin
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
		"icon_changed": input.IconFileID != nil,
	})
	a.getPublicSite(c)
}

const publicIconTicketTTL = 15 * time.Minute

var errPublicIconTicket = errors.New("图标上传凭证已失效，请重新上传")

func (a *API) publicSiteUploadToken(c *gin.Context) {
	ctx := c.Request.Context()
	client, err := a.d.Settings.GFSConfig(ctx)
	if err != nil {
		publicSiteGFSError(c, err)
		return
	}
	ticket := rand.Text()
	if err := a.d.MC.Set(ctx, publicIconTicketKey(c, ticket), client.Origin(), publicIconTicketTTL); err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "签发图标上传凭证失败", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, struct {
		gfs.UploadResponse
		Ticket string `json:"upload_ticket"`
	}{client.IconUploadPolicy(ticket), ticket})
}

func (a *API) validatePublicSiteIcon(c *gin.Context, id int64, ticket string) (string, error) {
	if ticket == "" || len(ticket) > 64 {
		return "", gfs.ErrInvalidIcon
	}
	ctx := c.Request.Context()
	client, err := a.d.Settings.GFSConfig(ctx)
	if err != nil {
		return "", err
	}
	origin, found, err := a.d.MC.Get(ctx, publicIconTicketKey(c, ticket))
	if err != nil {
		return "", err
	}
	if !found || origin != client.Origin() {
		return "", errPublicIconTicket
	}
	return origin, client.ValidateIcon(ctx, id, ticket)
}

func publicIconTicketKey(c *gin.Context, ticket string) string {
	return "wxcp:gfs:site-icon:" + strconv.FormatInt(adminsession.UserID(c), 10) + ":" + ticket
}

func publicSiteGFSError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gfs.ErrNotConfigured), errors.Is(err, gfs.ErrUnavailable):
		httpx.ErrorL(c, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, errPublicIconTicket):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, gfs.ErrInvalidIcon):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "官网图标操作失败", err)
	}
}
