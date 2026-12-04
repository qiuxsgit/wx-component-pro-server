package adminapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

func (a *API) getPublicSite(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	value, err := a.d.Settings.ConsoleURL(c.Request.Context())
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取官网设置失败", err)
		return
	}
	httpx.OK(c, gin.H{"console_url": value})
}

func (a *API) updatePublicSite(c *gin.Context) {
	var input struct {
		ConsoleURL *string `json:"console_url"`
	}
	if c.ShouldBindJSON(&input) != nil || input.ConsoleURL == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供工作台地址")
		return
	}
	value, err := a.d.Settings.UpdateConsoleURL(c.Request.Context(), *input.ConsoleURL)
	if errors.Is(err, platformsetting.ErrInvalidConsoleURL) {
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "保存官网设置失败", err)
		return
	}
	oplog.SetDetail(c, map[string]any{"console_url": value})
	httpx.OK(c, gin.H{"console_url": value})
}
