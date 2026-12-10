package adminapi

import "github.com/gin-gonic/gin"

func (a *API) registerOfficialAIPrompts(g *gin.RouterGroup) {
	agent := g.Group("/platform/ai-agent", requireAIOperator)
	agent.PUT("/model", aiConfigUpgraded)
	prompts := agent.Group("/prompts")
	prompts.GET("", aiConfigUpgraded)
	prompts.GET("/:id/versions", aiConfigUpgraded)
	prompts.POST("/rules", aiConfigUpgraded)
	prompts.PUT("/:id", aiConfigUpgraded)
	prompts.POST("/:id/restore", aiConfigUpgraded)
}
