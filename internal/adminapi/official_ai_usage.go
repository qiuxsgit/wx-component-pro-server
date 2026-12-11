package adminapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/aicredit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

var usageZone = time.FixedZone("Asia/Shanghai", 8*60*60)

func (a *API) registerOfficialAIUsage(g *gin.RouterGroup) {
	usage := g.Group("/platform/ai-usage", requireAIOperator)
	usage.GET("", a.listOfficialAIUsage)
	usage.GET("/analysis", a.analyzeOfficialAIUsage)
	usage.GET("/options", a.officialAIUsageOptions)
	usage.GET("/:id", a.getOfficialAIUsage)
}

func (a *API) listOfficialAIUsage(c *gin.Context) {
	filter, ok := readUsageFilter(c)
	if !ok {
		return
	}
	filter.Limit, filter.Offset = listPage(c)
	items, total, err := a.d.OfficialAICredits.ListUsage(c.Request.Context(), filter)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取 AI 消耗记录失败", err)
		return
	}
	httpx.OK(c, gin.H{"items": items, "total": total})
}

func (a *API) getOfficialAIUsage(c *gin.Context) {
	id, ok := positiveParam(c, "id")
	if !ok {
		return
	}
	item, err := a.d.OfficialAICredits.UsageDetail(c.Request.Context(), id)
	switch {
	case err == aicredit.ErrNotFound:
		httpx.ErrorL(c, http.StatusNotFound, "AI 消耗记录不存在")
	case err != nil:
		httpx.Fail(c, http.StatusInternalServerError, "读取 AI 消耗详情失败", err)
	default:
		httpx.OK(c, item)
	}
}

func (a *API) analyzeOfficialAIUsage(c *gin.Context) {
	filter, ok := readUsageFilter(c)
	if !ok {
		return
	}
	group := c.DefaultQuery("group", "agent")
	if group != "agent" && group != "workspace" && group != "user" {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择有效的成本分组")
		return
	}
	item, err := a.d.OfficialAICredits.AnalyzeUsage(c.Request.Context(), filter, group)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取 AI 成本分析失败", err)
		return
	}
	httpx.OK(c, item)
}

func (a *API) officialAIUsageOptions(c *gin.Context) {
	filter, ok := readUsageFilter(c)
	if !ok {
		return
	}
	item, err := a.d.OfficialAICredits.UsageOptions(c.Request.Context(), filter)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取 AI 消耗筛选项失败", err)
		return
	}
	httpx.OK(c, item)
}

func readUsageFilter(c *gin.Context) (aicredit.UsageFilter, bool) {
	var filter aicredit.UsageFilter
	today := time.Now().In(usageZone).Format(time.DateOnly)
	end, err := time.ParseInLocation(time.DateOnly, c.DefaultQuery("end", today), usageZone)
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "结束日期格式须为 YYYY-MM-DD")
		return filter, false
	}
	start, err := time.ParseInLocation(time.DateOnly, c.DefaultQuery("start", end.AddDate(0, 0, -6).Format(time.DateOnly)), usageZone)
	if err != nil || start.After(end) || end.Sub(start) >= 366*24*time.Hour {
		httpx.ErrorL(c, http.StatusBadRequest, "日期格式须为 YYYY-MM-DD，区间最多 366 天")
		return filter, false
	}
	filter.From, filter.Until = start.UTC(), end.AddDate(0, 0, 1).UTC()
	for _, field := range []struct {
		name  string
		value **int64
	}{
		{"workspace_id", &filter.WorkspaceID},
		{"agent_id", &filter.AgentID},
		{"user_id", &filter.UserID},
	} {
		raw := c.Query(field.name)
		if raw == "" {
			continue
		}
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || field.name != "agent_id" && id <= 0 {
			httpx.ErrorL(c, http.StatusBadRequest, "请选择有效的 AI 消耗筛选项")
			return filter, false
		}
		*field.value = &id
	}
	filter.Model, filter.Source = c.Query("model"), c.Query("source")
	switch filter.Source {
	case "", "official", "estimated", "reconciled", "unknown":
		return filter, true
	default:
		httpx.ErrorL(c, http.StatusBadRequest, "请选择有效的用量来源")
		return filter, false
	}
}
