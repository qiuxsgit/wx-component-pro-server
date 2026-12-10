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
	a.write(prices, http.MethodPost, "", oplog.ActionOfficialAIPriceUpdate, a.saveOfficialAIPrice)
	a.write(prices, http.MethodPut, "/:id", oplog.ActionOfficialAIPriceUpdate, a.saveOfficialAIPrice)
	a.write(prices, http.MethodDelete, "/:id", oplog.ActionOfficialAIPriceUpdate, a.deleteOfficialAIPrice)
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
	case errors.Is(err, oaedit.ErrPriceInput), errors.Is(err, oaedit.ErrPriceOverlap):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, oaedit.ErrPriceConflict):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "读取或保存 AI 模型定价失败", err)
	}
}
