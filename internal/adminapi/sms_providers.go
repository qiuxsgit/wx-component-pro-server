package adminapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
)

func (a *API) getSMSProviders(c *gin.Context) {
	views, err := a.d.SMSProviders.List(c.Request.Context())
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取短信供应商失败", err)
		return
	}
	httpx.OK(c, gin.H{"providers": views})
}
func (a *API) updateSMSProviders(c *gin.Context) {
	var input struct {
		Providers []sms.ProviderConfig `json:"providers"`
	}
	if c.ShouldBindJSON(&input) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "短信供应商配置格式错误")
		return
	}
	views, err := a.d.SMSProviders.Update(c.Request.Context(), input.Providers)
	if errors.Is(err, sms.ErrProviderConfig) {
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "保存短信供应商失败", err)
		return
	}
	detail := make([]gin.H, 0, len(views))
	for _, v := range views {
		detail = append(detail, gin.H{"provider": v.Provider, "enabled": v.Enabled, "access_key_id_configured": v.AccessKeyIDConfigured, "access_key_secret_configured": v.AccessKeySecretConfigured})
	}
	oplog.SetDetail(c, map[string]any{"providers": detail})
	httpx.NoData(c)
}
