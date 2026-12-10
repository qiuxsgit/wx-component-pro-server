package userapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

type WorkspaceCreditReader interface {
	Balance(context.Context, int64) (aicredit.Balance, error)
	ListLedger(context.Context, int64, string, aicredit.LedgerCursor, int) (aicredit.LedgerPage, error)
}

func (a *API) registerWorkspaceCredits(g *gin.RouterGroup) {
	const path = "/tenants/:tid/ai-credits"
	a.reg(g, http.MethodGet, path+"/balance", PermMember, "", a.workspaceCreditBalance)
	a.reg(g, http.MethodGet, path+"/ledger", PermMember, "", a.workspaceCreditLedger)
}

func (a *API) workspaceCreditBalance(c *gin.Context) {
	reader := a.deps.WorkspaceCredits
	if reader == nil {
		httpx.ErrorL(c, http.StatusServiceUnavailable, "工作空间点数暂不可用")
		return
	}
	balance, err := reader.Balance(c.Request.Context(), tenantID(c))
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, struct {
		aicredit.Balance
		SettlementRetryAfterMS int64 `json:"settlement_retry_after_ms"`
	}{balance, aicredit.SettlementRetryDelay.Milliseconds()})
}

func (a *API) workspaceCreditLedger(c *gin.Context) {
	reader := a.deps.WorkspaceCredits
	if reader == nil {
		httpx.ErrorL(c, http.StatusServiceUnavailable, "工作空间点数暂不可用")
		return
	}
	var query struct {
		Filter   string `form:"filter" binding:"omitempty,oneof=gain spend"`
		BeforeID int64  `form:"before_id" binding:"min=0"`
		BeforeAt int64  `form:"before_at" binding:"min=0"`
		Limit    int    `form:"limit,default=20" binding:"min=1,max=50"`
	}
	if err := c.ShouldBindQuery(&query); err != nil || (query.BeforeID == 0) != (query.BeforeAt == 0) {
		httpx.ErrorL(c, http.StatusBadRequest, "分页或筛选参数无效")
		return
	}
	page, err := reader.ListLedger(c.Request.Context(), tenantID(c), query.Filter,
		aicredit.LedgerCursor{ID: query.BeforeID, RecordedAt: query.BeforeAt}, query.Limit)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, page)
}
