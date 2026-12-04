package adminapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

func (a *API) listSystemSettings(c *gin.Context) {
	items, err := a.d.Settings.ListSettings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取系统设置失败", err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) updateSystemSetting(c *gin.Context) {
	key := c.Param("key")
	oplog.SetDetail(c, map[string]any{"key": key})
	var body struct {
		Value  *string `json:"value"`
		Remark *string `json:"remark"`
	}
	if c.ShouldBindJSON(&body) != nil || body.Remark == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请提供配置备注")
		return
	}
	item, err := a.d.Settings.UpdateSetting(c.Request.Context(), key, body.Value, *body.Remark)
	switch {
	case errors.Is(err, platformsetting.ErrSettingNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, err.Error())
	case errors.Is(err, platformsetting.ErrInvalid):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case err != nil:
		httpx.Fail(c, http.StatusInternalServerError, "保存系统设置失败", err)
	default:
		httpx.OK(c, item)
	}
}
