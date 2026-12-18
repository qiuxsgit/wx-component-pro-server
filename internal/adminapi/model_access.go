package adminapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
)

func (a *API) registerModelAccess(g *gin.RouterGroup) {
	group := g.Group("/platform/ai-model-access", requireAIOperator)
	group.GET("", a.listModelAccess)
	group.GET("/:id", a.getModelAccess)
}

func (a *API) listModelAccess(c *gin.Context) {
	f, ok := readUsageFilter(c)
	if !ok {
		return
	}
	filter := oaedit.AccessFilter{From: f.From, Until: f.Until, WorkspaceID: f.WorkspaceID, UserID: f.UserID, Model: f.Model,
		State: c.Query("state"), Request: strings.TrimSpace(c.Query("request"))}
	switch filter.State {
	case "", "success", "failed", "timeout", "canceled":
	default:
		httpx.ErrorL(c, http.StatusBadRequest, "请选择有效的访问状态")
		return
	}
	filter.Limit, filter.Offset = listPage(c)
	items, total, err := a.d.OfficialAIModels.ListModelAccess(c.Request.Context(), filter)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取模型访问记录失败", err)
		return
	}
	httpx.OK(c, gin.H{"items": items, "total": total})
}

func (a *API) getModelAccess(c *gin.Context) {
	id, ok := positiveParam(c, "id")
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	detail, err := a.d.OfficialAIModels.ModelAccessDetail(c.Request.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.ErrorL(c, http.StatusNotFound, "模型访问记录不存在")
	case err != nil:
		httpx.Fail(c, http.StatusInternalServerError, "读取模型访问详情失败", err)
	default:
		httpx.OK(c, detail)
	}
}
