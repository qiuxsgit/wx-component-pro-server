package adminapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

func (a *API) registerAIAgents(g *gin.RouterGroup) {
	agents := g.Group("/platform/ai-agents", requireAIOperator)
	agents.GET("", a.listAIAgents)
	a.write(agents, http.MethodPost, "", oplog.ActionAIAgentUpdate, a.saveAIAgent)
	a.write(agents, http.MethodPut, "/:id", oplog.ActionAIAgentUpdate, a.saveAIAgent)
	a.write(agents, http.MethodPut, "/:id/status", oplog.ActionAIAgentUpdate, a.setAIAgentStatus)
	a.write(agents, http.MethodDelete, "/:id", oplog.ActionAIAgentUpdate, a.deleteAIAgent)

	assets := g.Group("/platform/ai-assets/:kind", requireAIOperator)
	assets.GET("", a.listAIAssets)
	a.write(assets, http.MethodPost, "", oplog.ActionOfficialAIPromptUpdate, a.saveAIAsset)
	a.write(assets, http.MethodPut, "/:id", oplog.ActionOfficialAIPromptUpdate, a.saveAIAsset)
	a.write(assets, http.MethodDelete, "/:id", oplog.ActionOfficialAIPromptUpdate, a.deleteAIAsset)

	providers := g.Group("/platform/ai-providers", requireAIOperator)
	providers.GET("", a.listAIProviders)
	providers.GET("/:id/models", a.listAIProviderModels)
	a.write(providers, http.MethodPost, "", oplog.ActionAIProviderUpdate, a.saveAIProvider)
	a.write(providers, http.MethodPut, "/:id", oplog.ActionAIProviderUpdate, a.saveAIProvider)
	a.write(providers, http.MethodDelete, "/:id", oplog.ActionAIProviderUpdate, a.deleteAIProvider)
}

func (a *API) listAIAgents(c *gin.Context) {
	list, err := a.d.AIAgents.List(c.Request.Context())
	if err != nil {
		aiAdminError(c, err)
		return
	}
	httpx.OK(c, list)
}

func (a *API) saveAIAgent(c *gin.Context) {
	id, ok := aiRecordID(c)
	if !ok {
		return
	}
	var input oaedit.AgentInput
	if c.ShouldBindJSON(&input) != nil {
		aiAdminError(c, oaedit.ErrAgentInput)
		return
	}
	item, err := a.d.AIAgents.Save(c.Request.Context(), id, input)
	if err != nil {
		aiAdminError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"agent_id": item.ID, "role": item.Role, "name": item.Name, "provider_id": item.ProviderID, "model": item.Model})
	aiSaved(c, id, item)
}

func (a *API) setAIAgentStatus(c *gin.Context) {
	id, ok := aiRecordID(c)
	if !ok {
		return
	}
	var input struct {
		Enabled  *bool           `json:"enabled" binding:"required"`
		Expected json.RawMessage `json:"expected_active_id" binding:"required"`
	}
	if c.ShouldBindJSON(&input) != nil {
		aiAdminError(c, oaedit.ErrAgentInput)
		return
	}
	expected, err := parseExpectedAgent(input.Expected)
	if err != nil {
		aiAdminError(c, err)
		return
	}
	previous, err := a.d.AIAgents.SetActive(c.Request.Context(), id, *input.Enabled, expected)
	if err != nil {
		aiAdminError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"agent_id": id, "enabled": *input.Enabled, "previous_agent_id": previous})
	httpx.NoData(c)
}

func parseExpectedAgent(raw json.RawMessage) (*int64, error) {
	var text *string
	if err := json.Unmarshal(raw, &text); err != nil {
		return nil, oaedit.ErrAgentInput
	}
	if text == nil {
		return nil, nil
	}
	id, err := strconv.ParseInt(*text, 10, 64)
	if err != nil || id == 0 {
		return nil, oaedit.ErrAgentInput
	}
	return &id, nil
}

func (a *API) deleteAIAgent(c *gin.Context) {
	id, ok := aiRecordID(c)
	if !ok {
		return
	}
	aiDeleted(c, a.d.AIAgents.Delete(c.Request.Context(), id), map[string]any{"agent_id": id})
}

func (a *API) listAIAssets(c *gin.Context) {
	items, err := a.d.AIAgents.ListAssets(c.Request.Context(), c.Param("kind"))
	if err != nil {
		aiAdminError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) saveAIAsset(c *gin.Context) {
	id, ok := aiRecordID(c)
	if !ok {
		return
	}
	var input struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if c.ShouldBindJSON(&input) != nil {
		aiAdminError(c, oaedit.ErrAssetInput)
		return
	}
	item, err := a.d.AIAgents.SaveAsset(c.Request.Context(), id, c.Param("kind"), input.Name, input.Content)
	if err != nil {
		aiAdminError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"asset_id": item.ID, "kind": item.Kind, "name": item.Name})
	aiSaved(c, id, item)
}

func (a *API) deleteAIAsset(c *gin.Context) {
	id, ok := aiRecordID(c)
	if !ok {
		return
	}
	kind := c.Param("kind")
	aiDeleted(c, a.d.AIAgents.DeleteAsset(c.Request.Context(), id, kind), map[string]any{"asset_id": id, "kind": kind})
}

func (a *API) listAIProviders(c *gin.Context) {
	items, err := a.d.OfficialAIModels.Providers(c.Request.Context())
	if err != nil {
		aiAdminError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) listAIProviderModels(c *gin.Context) {
	id, ok := aiRecordID(c)
	if !ok {
		return
	}
	items, err := a.d.OfficialAIModels.ProviderModels(c.Request.Context(), id)
	if err != nil {
		aiAdminError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) saveAIProvider(c *gin.Context) {
	id, ok := aiRecordID(c)
	if !ok {
		return
	}
	var input oaedit.ProviderInput
	if c.ShouldBindJSON(&input) != nil {
		aiAdminError(c, oaedit.ErrProviderInput)
		return
	}
	item, err := a.d.OfficialAIModels.SaveProvider(c.Request.Context(), id, input)
	if err != nil {
		aiAdminError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"provider_id": item.ID, "platform": item.Platform, "action": providerAction(input)})
	aiSaved(c, id, item)
}

func providerAction(input oaedit.ProviderInput) string {
	if input.ClearWebhookSecret {
		return "clear_webhook_secret"
	}
	if input.WebhookSecret != nil && strings.TrimSpace(*input.WebhookSecret) != "" {
		return "set_webhook_secret"
	}
	return "update"
}

func (a *API) deleteAIProvider(c *gin.Context) {
	id, ok := aiRecordID(c)
	if !ok {
		return
	}
	aiDeleted(c, a.d.OfficialAIModels.DeleteProvider(c.Request.Context(), id), map[string]any{"provider_id": id})
}

func aiRecordID(c *gin.Context) (int64, bool) {
	if c.Request.Method == http.MethodPost {
		return 0, true
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "配置 ID 无效")
		return 0, false
	}
	return id, true
}

func aiSaved(c *gin.Context, id int64, item any) {
	if id == 0 {
		httpx.Created(c, item)
		return
	}
	httpx.OK(c, item)
}

func aiDeleted(c *gin.Context, err error, detail map[string]any) {
	if err != nil {
		aiAdminError(c, err)
		return
	}
	oplog.SetDetail(c, detail)
	httpx.NoData(c)
}

func aiAdminError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, oaedit.ErrAgentNotFound), errors.Is(err, oaedit.ErrProviderNotFound), errors.Is(err, oaedit.ErrPromptNotFound):
		httpx.ErrorL(c, http.StatusNotFound, err.Error())
	case errors.Is(err, oaedit.ErrAgentChanged):
		httpx.ErrorS(c, httpx.SubAIAgentChanged, err.Error())
	case errors.Is(err, oaedit.ErrAgentInUse), errors.Is(err, oaedit.ErrAIReferenced):
		httpx.ErrorS(c, httpx.SubAIConfigInUse, err.Error())
	case errors.Is(err, oaedit.ErrProviderName):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, oaedit.ErrProviderCatalog):
		httpx.ErrorL(c, http.StatusBadGateway, err.Error())
	case errors.Is(err, oaedit.ErrPromptMissing), errors.Is(err, oaedit.ErrAgentInput), errors.Is(err, oaedit.ErrAssetInput), errors.Is(err, oaedit.ErrPromptTooLong),
		errors.Is(err, oaedit.ErrProviderInput), errors.Is(err, oaedit.ErrAgentBilling),
		errors.Is(err, oaedit.ErrModelInput), errors.Is(err, oaedit.ErrModelPrice), errors.Is(err, oaedit.ErrModelBilling),
		errors.Is(err, oaedit.ErrModelKeyRequired), errors.Is(err, oaedit.ErrModelKeyInvalid), errors.Is(err, oaedit.ErrModelEndpoint):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "AI 配置操作失败", err)
	}
}

func aiConfigUpgraded(c *gin.Context) {
	httpx.ErrorS(c, httpx.SubAIConfigUpgraded, "AI 配置已升级，请刷新管理端")
}
