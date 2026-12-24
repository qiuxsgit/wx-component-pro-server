package adminapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaedit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

func (a *API) registerOfficialAICredits(g *gin.RouterGroup) {
	settings := g.Group("/platform/ai-credit-settings", requireAIOperator)
	settings.GET("", a.getOfficialAICreditSettings)
	a.write(settings, http.MethodPut, "", oplog.ActionOfficialAICreditUpdate, a.saveOfficialAICreditSettings)

	credits := g.Group("/tenants/:tid/ai-credits", requireAIOperator)
	credits.GET("", a.listOfficialAICredits)
	a.write(credits, http.MethodPost, "/adjustments", oplog.ActionOfficialAICreditUpdate, a.adjustOfficialAICredits)
	a.write(credits, http.MethodPost, "/:id/reconcile", oplog.ActionOfficialAICreditUpdate, a.reconcileOfficialAICredits)
	a.registerOfficialAIUsage(g)
}

func (a *API) getOfficialAICreditSettings(c *gin.Context) {
	item, err := a.d.OfficialAICredits.Config(c.Request.Context())
	if err != nil {
		officialAICreditError(c, err)
		return
	}
	httpx.OK(c, item)
}

func (a *API) saveOfficialAICreditSettings(c *gin.Context) {
	var in struct {
		PointValue string `json:"point_value"`
		Enabled    *bool  `json:"enabled"`
	}
	if c.ShouldBindJSON(&in) != nil {
		officialAICreditError(c, aicredit.ErrInput)
		return
	}
	in.PointValue = strings.TrimSpace(in.PointValue)
	before, after, err := a.d.OfficialAICredits.SaveConfig(c.Request.Context(), in.PointValue, in.Enabled)
	if err != nil {
		officialAICreditError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"before": before, "after": after})
	httpx.NoData(c)
}

func (a *API) creditWorkspace(c *gin.Context) (int64, bool) {
	id, ok := positiveParam(c, "tid")
	if !ok {
		return 0, false
	}
	if _, err := a.d.Tenants.Get(c.Request.Context(), id); err != nil {
		tenantOperationError(c, err)
		return 0, false
	}
	return id, true
}

func (a *API) listOfficialAICredits(c *gin.Context) {
	id, ok := a.creditWorkspace(c)
	if !ok {
		return
	}
	kind := c.Query("kind")
	if kind != "" && kind != "run" && kind != "adjust" {
		officialAICreditError(c, aicredit.ErrInput)
		return
	}
	ctx := c.Request.Context()
	if err := a.d.OfficialAICredits.Expire(ctx, id); err != nil {
		officialAICreditError(c, err)
		return
	}
	balance, err := a.d.OfficialAICredits.Balance(ctx, id)
	if err != nil {
		officialAICreditError(c, err)
		return
	}
	limit, offset := listPage(c)
	items, total, err := a.d.OfficialAICredits.List(ctx, id, kind, limit, offset)
	if err != nil {
		officialAICreditError(c, err)
		return
	}
	httpx.OK(c, gin.H{"balance": balance, "items": items, "total": total})
}

func (a *API) adjustOfficialAICredits(c *gin.Context) {
	id, ok := a.creditWorkspace(c)
	if !ok {
		return
	}
	var input aicredit.Adjustment
	if c.ShouldBindJSON(&input) != nil {
		officialAICreditError(c, aicredit.ErrInput)
		return
	}
	input.WorkspaceID, input.ActorID = id, adminsession.UserID(c)
	entry, err := a.d.OfficialAICredits.Adjust(c.Request.Context(), input)
	if err != nil {
		officialAICreditError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"tenant_id": id, "entry_id": entry.ID, "points": entry.Points})
	httpx.Created(c, entry)
}

func (a *API) reconcileOfficialAICredits(c *gin.Context) {
	workspaceID, ok := a.creditWorkspace(c)
	if !ok {
		return
	}
	id, ok := positiveParam(c, "id")
	if !ok {
		return
	}
	var input creditReconciliation
	if c.ShouldBindJSON(&input) != nil {
		officialAICreditError(c, aicredit.ErrInput)
		return
	}
	usage, err := input.stages()
	if err != nil {
		officialAICreditError(c, err)
		return
	}
	if err := a.d.OfficialAICredits.Reconcile(c.Request.Context(), workspaceID, id, adminsession.UserID(c), input.Reason, usage); err != nil {
		officialAICreditError(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"tenant_id": workspaceID, "entry_id": id, "release": input.Release})
	httpx.NoData(c)
}

type creditReconciliation struct {
	Release bool   `json:"release"`
	Reason  string `json:"reason"`
	Usage   []struct {
		Index       *int               `json:"index"`
		ImageUsage  *oaedit.ImageUsage `json:"image_usage"`
		ServiceTier string             `json:"service_tier"`
		Usage       *struct {
			InputHit  *int64 `json:"input_hit"`
			InputMiss *int64 `json:"input_miss"`
			Output    *int64 `json:"output"`
		} `json:"usage"`
	} `json:"usage"`
}

func (input creditReconciliation) stages() ([]aicredit.StageUsage, error) {
	if input.Release {
		if len(input.Usage) != 0 {
			return nil, aicredit.ErrInput
		}
		return []aicredit.StageUsage{{Release: true}}, nil
	}
	usage := make([]aicredit.StageUsage, 0, len(input.Usage))
	for _, stage := range input.Usage {
		counts := stage.Usage
		if stage.Index == nil || (counts == nil) == (stage.ImageUsage == nil) {
			return nil, aicredit.ErrInput
		}
		if stage.ImageUsage != nil {
			usage = append(usage, aicredit.StageUsage{Index: *stage.Index, ImageUsage: stage.ImageUsage, ServiceTier: stage.ServiceTier})
			continue
		}
		if counts.InputHit == nil || counts.InputMiss == nil || counts.Output == nil {
			return nil, aicredit.ErrInput
		}
		usage = append(usage, aicredit.StageUsage{Index: *stage.Index, Usage: oaedit.TokenUsage{
			InputHit: *counts.InputHit, InputMiss: *counts.InputMiss, Output: *counts.Output,
		}})
	}
	return usage, nil
}

func officialAICreditError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, aicredit.ErrNotFound):
		httpx.ErrorL(c, http.StatusNotFound, err.Error())
	case errors.Is(err, aicredit.ErrDuplicate), errors.Is(err, aicredit.ErrState):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, aicredit.ErrInsufficient), errors.Is(err, aicredit.ErrInput), errors.Is(err, aicredit.ErrAmount), errors.Is(err, oaedit.ErrAgentBilling), errors.Is(err, oaedit.ErrPriceUnavailable):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	default:
		httpx.Fail(c, http.StatusInternalServerError, "读取或保存 AI 额度失败", err)
	}
}
