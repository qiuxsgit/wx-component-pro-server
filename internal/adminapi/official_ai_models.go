package adminapi

import (
	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

func requireAIOperator(c *gin.Context) {
	switch adminsession.Role(c) {
	case adminuser.RoleOwner, adminuser.RoleAdmin:
		c.Next()
	default:
		httpx.ErrorS(c, httpx.SubForbidden, "无权管理公众号 AI 配置")
		c.Abort()
	}
}

func (a *API) registerOfficialAIModels(g *gin.RouterGroup) {
	models := g.Group("/platform/ai-models", requireAIOperator)
	models.GET("", aiConfigUpgraded)
	models.POST("", aiConfigUpgraded)
	models.PUT("/:id", aiConfigUpgraded)
	models.PUT("/active", aiConfigUpgraded)
}
