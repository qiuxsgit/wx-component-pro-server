package userapi

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	oa "gitee.com/qiuxsgit/wx-component-pro-server/internal/officialcontent"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *API) registerOfficialImages(register contentRegister) {
	jobs := oa.ImageJobs{Content: a.deps.OfficialContent, Model: a.deps.OfficialImageModel}
	if a.deps.OfficialAICredits != nil {
		jobs.Credits = a.deps.OfficialAICredits
		jobs.Usage = a.deps.OfficialAICredits
	}
	register("POST", "/image-jobs/quote", tenantperm.OfficialContentManage, "", func(c *gin.Context, scope oa.Scope) (any, error) {
		var input oa.ImageJobInput
		if err := bindContent(c, &input); err != nil {
			return nil, err
		}
		quote, err := jobs.Quote(c.Request.Context(), scope, input)
		return imageJobResponse(c, quote, err)
	})
	register("POST", "/image-jobs", tenantperm.OfficialContentManage, "oa.ai.image", func(c *gin.Context, scope oa.Scope) (any, error) {
		var input oa.ImageJobInput
		if err := bindContent(c, &input); err != nil {
			return nil, err
		}
		job, err := jobs.Start(c.Request.Context(), scope, currentUser(c).ID, input)
		if err == nil {
			oplog.SetDetail(c, map[string]any{"image_job_id": strconv.FormatInt(job.ID, 10), "purpose": job.Purpose})
		}
		return imageJobResponse(c, job, err)
	})
	register("GET", "/image-jobs/:id", PermMember, "", func(c *gin.Context, scope oa.Scope) (any, error) {
		id, ok := positiveID(c.Param("id"))
		if !ok {
			return nil, oa.ErrNotFound
		}
		job, err := jobs.Get(c.Request.Context(), scope, id)
		return imageJobResponse(c, job, err)
	})
	register("GET", "/image-jobs", PermMember, "", func(c *gin.Context, scope oa.Scope) (any, error) {
		draftID, ok := positiveID(c.Query("draft_id"))
		if !ok {
			return nil, oa.InputError("请选择已保存的草稿")
		}
		items, err := jobs.List(c.Request.Context(), scope, draftID, c.Query("article_id"))
		return imageJobResponse(c, gin.H{"items": items}, err)
	})
}

func imageJobResponse(c *gin.Context, data any, err error) (any, error) {
	switch {
	case errors.Is(err, aicredit.ErrQuoteChanged):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, oaedit.ErrModelNotFound):
		httpx.ErrorL(c, http.StatusServiceUnavailable, "暂未配置可用的图片生成模型")
	case errors.Is(err, aicredit.ErrInput), errors.Is(err, aicredit.ErrInsufficient),
		errors.Is(err, aicredit.ErrDuplicate), errors.Is(err, aicredit.ErrAlreadyStarted),
		errors.Is(err, aicredit.ErrUnavailable), errors.Is(err, oaedit.ErrPriceUnavailable):
		officialAIChargeError(c, err)
	default:
		return data, err
	}
	return nil, nil
}
