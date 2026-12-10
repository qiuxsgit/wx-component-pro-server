package adminapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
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
	models.GET("", a.listOfficialAIModels)
	a.write(models, http.MethodPost, "", oplog.ActionOfficialAIModelUpdate, a.createOfficialAIModel)
	a.write(models, http.MethodPut, "/:id", oplog.ActionOfficialAIModelUpdate, a.updateOfficialAIModel)
	a.write(models, http.MethodPut, "/active", oplog.ActionOfficialAIModelUpdate, a.activateOfficialAIModel)
}

func (a *API) listOfficialAIModels(c *gin.Context) {
	result, err := a.d.OfficialAIModels.List(c.Request.Context())
	if err != nil {
		officialAIModelError(c, err)
		return
	}
	httpx.OK(c, result)
}

func (a *API) createOfficialAIModel(c *gin.Context) {
	in, ok := bindAIModel(c)
	if !ok {
		return
	}
	item, err := a.d.OfficialAIModels.Create(c.Request.Context(), in)
	if err != nil {
		officialAIModelError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"model_id": item.ID})
	httpx.Created(c, item)
}

func (a *API) updateOfficialAIModel(c *gin.Context) {
	id, ok := positiveParam(c, "id")
	if !ok {
		return
	}
	in, ok := bindAIModel(c)
	if !ok {
		return
	}
	item, err := a.d.OfficialAIModels.Save(c.Request.Context(), id, in)
	if err != nil {
		officialAIModelError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"model_id": item.ID})
	httpx.OK(c, item)
}

func bindAIModel(c *gin.Context) (oaedit.ModelSettingsInput, bool) {
	var input struct {
		oaedit.ModelSettingsInput
		InputCost  *string `json:"input_cost"`
		OutputCost *string `json:"output_cost"`
	}
	if c.ShouldBindJSON(&input) != nil {
		officialAIModelError(c, oaedit.ErrModelInput)
		return input.ModelSettingsInput, false
	}
	if input.InputCost != nil || input.OutputCost != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "模型成本已迁入 AI 模型定价，请刷新管理端页面")
		return input.ModelSettingsInput, false
	}
	return input.ModelSettingsInput, true
}

func (a *API) activateOfficialAIModel(c *gin.Context) {
	var input struct {
		ID int64 `json:"id,string" binding:"gt=0"`
	}
	if c.ShouldBindJSON(&input) != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择模型")
		return
	}
	if err := a.d.OfficialAIModels.Activate(c.Request.Context(), input.ID); err != nil {
		officialAIModelError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"model_id": input.ID})
	httpx.NoData(c)
}

func officialAIModelError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, oaedit.ErrModelNotFound):
		httpx.ErrorL(c, http.StatusNotFound, err.Error())
	case errors.Is(err, oaedit.ErrModelInput), errors.Is(err, oaedit.ErrModelPrice), errors.Is(err, oaedit.ErrModelEndpoint),
		errors.Is(err, oaedit.ErrModelKeyRequired), errors.Is(err, oaedit.ErrModelKeyInvalid), errors.Is(err, oaedit.ErrModelBilling):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "读取或保存 AI 模型失败", err)
	}
}
