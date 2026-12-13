package opsapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

func (a *API) reconcileImages(c *gin.Context) {
	var input struct {
		Limit int `json:"limit"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	if c.ShouldBindJSON(&input) != nil || input.Limit < 1 || input.Limit > 100 {
		httpx.ErrorL(c, http.StatusBadRequest, "limit 须为 1 至 100")
		return
	}
	result, err := a.d.ImageReconcile(c.Request.Context(), input.Limit)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "补偿图片任务失败", err)
		return
	}
	httpx.OK(c, result)
}
