package adminapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

func (a *API) registerOfficialAIPrompts(g *gin.RouterGroup) {
	a.write(g.Group("/platform/ai-agent", requireAIOperator), http.MethodPut, "/model", oplog.ActionOfficialAIModelUpdate, a.bindOfficialAIAgentModel)
	prompts := g.Group("/platform/ai-agent/prompts", requireAIOperator)
	prompts.GET("", a.listOfficialAIPrompts)
	prompts.GET("/:id/versions", a.listOfficialAIPromptVersions)
	a.write(prompts, http.MethodPost, "/rules", oplog.ActionOfficialAIPromptUpdate, a.createOfficialAIRule)
	a.write(prompts, http.MethodPut, "/:id", oplog.ActionOfficialAIPromptUpdate, a.saveOfficialAIPrompt)
	a.write(prompts, http.MethodPost, "/:id/restore", oplog.ActionOfficialAIPromptUpdate, a.restoreOfficialAIPrompt)
}

func (a *API) listOfficialAIPrompts(c *gin.Context) {
	items, err := a.d.OfficialAIPrompts.List(c.Request.Context())
	if err != nil {
		officialAIPromptError(c, err)
		return
	}
	modelID, model, err := a.d.OfficialAIModels.AgentBinding(c.Request.Context(), oaedit.OfficialEditor)
	if err != nil {
		officialAIPromptError(c, err)
		return
	}
	httpx.OK(c, struct {
		Items   []oaedit.Prompt `json:"items"`
		Model   string          `json:"model"`
		ModelID *int64          `json:"model_id,string"`
	}{Items: items, Model: model, ModelID: modelID})
}

func (a *API) bindOfficialAIAgentModel(c *gin.Context) {
	var input struct {
		ModelID int64 `json:"model_id,string" binding:"gt=0"`
	}
	if c.ShouldBindJSON(&input) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择模型")
		return
	}
	if err := a.d.OfficialAIModels.BindModel(c.Request.Context(), oaedit.OfficialEditor, input.ModelID); err != nil {
		officialAIModelError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"agent": "official_editor", "model_id": input.ModelID})
	httpx.NoData(c)
}

func (a *API) listOfficialAIPromptVersions(c *gin.Context) {
	id, ok := officialAIPromptID(c)
	if !ok {
		return
	}
	items, err := a.d.OfficialAIPrompts.Versions(c.Request.Context(), id)
	if err != nil {
		officialAIPromptError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) createOfficialAIRule(c *gin.Context) {
	var body struct {
		Name    string `json:"name" binding:"required"`
		Content string `json:"content" binding:"required"`
	}
	if c.ShouldBindJSON(&body) != nil {
		officialAIPromptError(c, oaedit.ErrPromptInvalid)
		return
	}
	item, err := a.d.OfficialAIPrompts.CreateRule(c.Request.Context(), adminsession.UserID(c), body.Name, body.Content)
	if err != nil {
		officialAIPromptError(c, err)
		return
	}
	oplog.SetDetail(c, promptAudit(item))
	httpx.Created(c, item)
}

func (a *API) saveOfficialAIPrompt(c *gin.Context) {
	id, ok := officialAIPromptID(c)
	if !ok {
		return
	}
	var body struct {
		Content string `json:"content" binding:"required"`
		Version int    `json:"expected_version" binding:"min=1"`
	}
	if c.ShouldBindJSON(&body) != nil {
		officialAIPromptError(c, oaedit.ErrPromptInvalid)
		return
	}
	item, err := a.d.OfficialAIPrompts.Save(c.Request.Context(), id, body.Version, adminsession.UserID(c), body.Content)
	writeOfficialAIPrompt(c, item, err)
}

func (a *API) restoreOfficialAIPrompt(c *gin.Context) {
	id, ok := officialAIPromptID(c)
	if !ok {
		return
	}
	var body struct {
		VersionID int64 `json:"version_id,string" binding:"required"`
		Version   int   `json:"expected_version" binding:"min=1"`
	}
	if c.ShouldBindJSON(&body) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择要恢复的提示词版本")
		return
	}
	item, err := a.d.OfficialAIPrompts.Restore(c.Request.Context(), id, body.Version, adminsession.UserID(c), body.VersionID)
	writeOfficialAIPrompt(c, item, err)
}

func officialAIPromptID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "提示词 ID 无效")
		return 0, false
	}
	oplog.SetDetail(c, map[string]any{"prompt_id": id})
	return id, true
}

func writeOfficialAIPrompt(c *gin.Context, item oaedit.Prompt, err error) {
	if err != nil {
		officialAIPromptError(c, err)
		return
	}
	oplog.SetDetail(c, promptAudit(item))
	httpx.OK(c, item)
}

func promptAudit(item oaedit.Prompt) map[string]any {
	return map[string]any{"prompt_id": item.ID, "version_id": item.VersionID}
}

func officialAIPromptError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, oaedit.ErrPromptNotFound):
		httpx.ErrorL(c, http.StatusNotFound, err.Error())
	case errors.Is(err, oaedit.ErrPromptConflict):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, oaedit.ErrPromptInvalid), errors.Is(err, oaedit.ErrPromptTooLong):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "读取或保存 Agent 提示词失败", err)
	}
}
