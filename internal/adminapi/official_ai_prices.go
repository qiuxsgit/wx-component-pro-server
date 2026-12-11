package adminapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

func (a *API) registerOfficialAIPrices(g *gin.RouterGroup) {
	prices := g.Group("/platform/ai-model-prices", requireAIOperator)
	prices.GET("", a.listOfficialAIPrices)
	prices.GET("/billing", a.listAIModelBilling)
	prices.GET("/image-model", a.getAIImageModel)
	a.write(prices, http.MethodPut, "/image-model", oplog.ActionOfficialAIPriceUpdate, a.saveAIImageModel)
	a.write(prices, http.MethodPut, "/billing", oplog.ActionOfficialAIPriceUpdate, a.saveAIModelBilling)
	a.write(prices, http.MethodPost, "", oplog.ActionOfficialAIPriceUpdate, a.saveOfficialAIPrice)
	a.write(prices, http.MethodPut, "/:id", oplog.ActionOfficialAIPriceUpdate, a.saveOfficialAIPrice)
	a.write(prices, http.MethodDelete, "/:id", oplog.ActionOfficialAIPriceUpdate, a.deleteOfficialAIPrice)
}

func (a *API) getAIImageModel(c *gin.Context) {
	id, err := a.d.OfficialAIModels.ImageModelID(c.Request.Context())
	if err != nil {
		officialAIPriceError(c, err)
		return
	}
	httpx.OK(c, struct {
		ModelID *int64 `json:"model_id,string"`
	}{id})
}

func (a *API) saveAIImageModel(c *gin.Context) {
	var input struct {
		ModelID *int64 `json:"model_id,string"`
	}
	if c.ShouldBindJSON(&input) != nil || input.ModelID != nil && *input.ModelID <= 0 {
		officialAIPriceError(c, oaedit.ErrModelInput)
		return
	}
	if err := a.d.OfficialAIModels.SaveImageModel(c.Request.Context(), input.ModelID); err != nil {
		officialAIPriceError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"model_id": input.ModelID})
	httpx.OK(c, input)
}

func (a *API) listAIModelBilling(c *gin.Context) {
	items, err := a.d.OfficialAIModels.ListModelBilling(c.Request.Context())
	if err != nil {
		aiAdminError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) saveAIModelBilling(c *gin.Context) {
	var input oaedit.ModelBillingInput
	if c.ShouldBindJSON(&input) != nil {
		aiAdminError(c, oaedit.ErrModelInput)
		return
	}
	item, err := a.d.OfficialAIModels.SaveModelBilling(c.Request.Context(), input)
	if err != nil {
		aiAdminError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"model_id": item.ID, "provider_id": item.ProviderID, "model": item.Model})
	httpx.OK(c, item)
}

func (a *API) listOfficialAIPrices(c *gin.Context) {
	items, err := a.d.OfficialAIModels.ListPrices(c.Request.Context())
	if err != nil {
		officialAIPriceError(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (a *API) saveOfficialAIPrice(c *gin.Context) {
	var id int64
	if c.Request.Method == http.MethodPut {
		var ok bool
		id, ok = priceID(c)
		if !ok {
			return
		}
	}
	var input oaedit.PriceInput
	if c.ShouldBindJSON(&input) != nil {
		officialAIPriceError(c, oaedit.ErrPriceInput)
		return
	}
	item, err := a.d.OfficialAIModels.SavePrice(c.Request.Context(), id, input)
	if err != nil {
		officialAIPriceError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"model_id": item.ModelID, "price_id": item.ID})
	if id == 0 {
		httpx.Created(c, item)
		return
	}
	httpx.OK(c, item)
}

func (a *API) deleteOfficialAIPrice(c *gin.Context) {
	id, ok := priceID(c)
	if !ok {
		return
	}
	if err := a.d.OfficialAIModels.DeletePrice(c.Request.Context(), id); err != nil {
		officialAIPriceError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"price_id": id})
	httpx.NoData(c)
}

func priceID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "定价版本 ID 无效")
		return 0, false
	}
	return id, true
}

func officialAIPriceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, oaedit.ErrPriceNotFound), errors.Is(err, oaedit.ErrModelNotFound):
		httpx.ErrorL(c, http.StatusNotFound, err.Error())
	case errors.Is(err, oaedit.ErrPriceInput), errors.Is(err, oaedit.ErrPriceOverlap), errors.Is(err, oaedit.ErrModelInput),
		errors.Is(err, oaedit.ErrPriceUnavailable), errors.Is(err, oaedit.ErrProviderNotFound):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, oaedit.ErrPriceConflict):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "读取或保存 AI 模型定价失败", err)
	}
}
