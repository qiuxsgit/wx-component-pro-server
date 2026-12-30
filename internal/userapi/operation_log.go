package userapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

func (a *API) operationLog(c *gin.Context) {
	var q struct {
		ActorType int       `form:"actor_type" binding:"oneof=0 1 2 3"`
		ActorID   string    `form:"actor_id"`
		AppID     string    `form:"authorizer_appid"`
		From      time.Time `form:"from"`
		To        time.Time `form:"to"`
		Limit     int       `form:"limit,default=50" binding:"min=1,max=200"`
		Offset    int       `form:"offset" binding:"min=0"`
	}
	if err := c.ShouldBindQuery(&q); err != nil || (!q.From.IsZero() && !q.To.IsZero() && q.From.After(q.To)) {
		httpx.ErrorL(c, http.StatusBadRequest, "分页或筛选参数无效")
		return
	}
	f := oplog.Filter{ActorType: q.ActorType, AppID: q.AppID, From: q.From, To: q.To, Limit: q.Limit, Offset: q.Offset}
	if q.ActorID != "" {
		id, ok := parseID(c, q.ActorID)
		if !ok {
			return
		}
		f.ActorID = id
	}
	rows, total, err := a.deps.Oplog.List(c.Request.Context(), tenantID(c), f)
	if err != nil {
		fail(c, err)
		return
	}
	out := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		name := r.Actor.Name
		if r.Actor.Type == oplog.ActorPlatform {
			name = "平台运营（" + name + "）"
		}
		out = append(out, gin.H{
			"id": strconv.FormatInt(r.ID, 10), "actor_id": strconv.FormatInt(r.Actor.ID, 10),
			"actor_type": r.Actor.Type, "actor_name": name, "tenant_id": strconv.FormatInt(tenantID(c), 10),
			"authorizer_appid": r.Target.AppID, "action": r.Action, "detail": r.Detail,
			"result": r.Result, "error_code": r.ErrorCode, "request_id": r.RequestID,
			"ip": r.IP, "created_at": r.CreatedAt,
		})
	}
	httpx.OK(c, gin.H{"items": out, "total": total})
}
