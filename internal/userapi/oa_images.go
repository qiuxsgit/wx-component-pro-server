package userapi

import (
	"context"
	"errors"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/imagejob"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"github.com/gin-gonic/gin"
)

func (a *API) registerOAImages(g *gin.RouterGroup) {
	jobs := a.deps.ImageJobs
	if jobs == nil {
		return
	}
	images := g.Group("/internal/oa/images")
	images.POST("/quote", imageHandler(a, jobs.Quote))
	images.POST("/jobs", imageHandler(a, jobs.Start))
	images.POST("/jobs/query", imageHandler(a, jobs.Query))
}

func imageHandler[I, O any](a *API, call func(context.Context, I) (O, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in I
		if !a.readOARequestLimit(c, &in, 128<<10) {
			return
		}
		out, err := call(c.Request.Context(), in)
		code := ""
		switch {
		case err == nil:
		case errors.Is(err, aicredit.ErrQuoteChanged):
			code = "quote_changed"
		case errors.Is(err, oaedit.ErrModelNotFound):
			code = "model"
		case errors.Is(err, oaedit.ErrPriceUnavailable):
			code = "price"
		case errors.Is(err, aicredit.ErrInput):
			code = "input"
		case errors.Is(err, aicredit.ErrInsufficient):
			code = "insufficient"
		case errors.Is(err, aicredit.ErrDuplicate):
			code = "duplicate"
		case errors.Is(err, aicredit.ErrAlreadyStarted):
			code = "started"
		case errors.Is(err, imagejob.ErrStorage):
			code = "storage"
		case errors.Is(err, imagejob.ErrPrompt):
			code = "prompt"
		case errors.Is(err, aicredit.ErrNotFound):
			code = "not_found"
		default:
			httpx.ErrorL(c, 503, "图片服务暂不可用")
			return
		}
		httpx.OK(c, gin.H{"Result": out, "Error": code})
	}
}
