package adminapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

// 分页上限。管理端只服务自己的账号，没有一次拉几千行的正当理由。
const (
	defaultPageSize = 50
	maxPageSize     = 200
)

// ticketStaleAfter 是 ticket「该到没到」的判定阈值。
// 微信每 10 分钟推一次，给一倍余量。
const ticketStaleAfter = 20 * time.Minute

func (a *API) registerPlatform(g *gin.RouterGroup) {
	g.GET("/platform/status", a.platformStatus)
	g.GET("/platform/callback-events", a.listCallbackEvents)
	g.GET("/platform/callback-events/:id", a.getCallbackEvent)
	a.write(g, http.MethodPost, "/platform/callback-events/:id/replay", string(tenantperm.CallbackReplay), a.replayCallbackEvent)
}

// platformStatus 汇报服务商自身的健康信号。
//
// [重要] 只回「有没有 / 什么时候 / 还剩多久」，绝不回凭据本身 ——
// 连前 4 位都不回。运维要判断的是「通不通」，不是「值对不对」。
func (a *API) platformStatus(c *gin.Context) {
	ctx := c.Request.Context()
	appID := a.d.Registry.ComponentAppID()

	out := gin.H{
		"initialized":     a.d.Registry.Initialized(),
		"component_appid": appID,
	}

	// ticket：component_secret 的 updated_at 就是「最近一次收到推送的时间」。
	ticket, err := a.d.Registry.ComponentRepo().Get(ctx, appID, component.KindVerifyTicket)
	switch {
	case err == nil:
		out["ticket_received_at"] = ticket.UpdatedAt
		out["ticket_stale"] = time.Since(ticket.UpdatedAt) > ticketStaleAfter
	case errors.Is(err, component.ErrNotFound):
		out["ticket_received_at"] = nil
		out["ticket_stale"] = true
	default:
		httpx.Fail(c, http.StatusInternalServerError, "获取 ticket 状态失败", err)
		return
	}

	// 服务商令牌：只回过期时刻，不回值。
	token, err := a.d.Registry.ComponentRepo().Get(ctx, appID, component.KindAccessToken)
	switch {
	case err == nil:
		out["component_token_expires_at"] = token.ExpiresAt
	case errors.Is(err, component.ErrNotFound):
		out["component_token_expires_at"] = nil
	default:
		httpx.Fail(c, http.StatusInternalServerError, "获取令牌状态失败", err)
		return
	}

	out["db_ok"] = a.d.DB.PingContext(ctx) == nil
	out["cache_ok"] = a.d.MC.Ping(ctx) == nil

	httpx.OK(c, out)
}

// clampInt 把查询参数夹进合法区间，非法值退回默认值。
//
// [重要] 夹取值是本层的责任：仓储层的 List 在 Limit=0 时会静默返回空页，
// 而 Limit 过大时会照单全收 —— 两种都不报错，越界只能在这里挡。
func clampInt(raw string, def, minVal, maxVal int) int {
	n, err := strconv.Atoi(raw)
	if err != nil {
		return def
	}
	if n < minVal {
		return minVal
	}
	if n > maxVal {
		return maxVal
	}
	return n
}

func (a *API) listCallbackEvents(c *gin.Context) {
	a.callbackEvents(c, nil)
}

func (a *API) callbackEvents(c *gin.Context, scope *callback.TenantScope) {
	f := callback.ListFilter{
		Scope:           scope,
		InfoType:        c.Query("info_type"),
		AuthorizerAppID: c.Query("authorizer_appid"),
		Limit:           clampInt(c.Query("limit"), defaultPageSize, 1, maxPageSize),
		Offset:          clampInt(c.Query("offset"), 0, 0, 1<<20),
	}
	if raw := c.Query("status"); raw != "" {
		// 上界从 2 放宽到 3（新增 StatusSkipped）。放宽校验是向后兼容的改动：
		// 老调用方传 0/1/2 照旧。
		n, err := strconv.Atoi(raw)
		if err != nil || n < int(callback.StatusReceived) || n > int(callback.StatusSkipped) {
			httpx.ErrorL(c, http.StatusBadRequest, "status 须为 0/1/2/3")
			return
		}
		s := int8(n)
		f.Status = &s
	}
	if f.AuthorizerAppID != "" && !appIDPattern.MatchString(f.AuthorizerAppID) {
		httpx.ErrorL(c, http.StatusBadRequest, "authorizer_appid 格式不合法")
		return
	}

	ctx := c.Request.Context()
	repo := a.d.Registry.CallbackRepo()

	events, err := repo.List(ctx, f)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "获取回调流水失败", err)
		return
	}
	total, err := repo.CountByFilter(ctx, f)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "统计回调流水失败", err)
		return
	}

	// 列表刻意不带 payload：那是全量解密内容，含凭据，只在详情端点出。
	items := make([]gin.H, 0, len(events))
	for _, e := range events {
		items = append(items, gin.H{
			"id":               strconv.FormatInt(e.ID, 10), // 字符串：BIGINT 超出 JS 安全整数范围
			"source":           e.Source,
			"authorizer_appid": e.AuthorizerAppID,
			"info_type":        e.InfoType,
			"msg_type":         e.MsgType,
			"process_status":   e.ProcessStatus,
			"process_error":    callbackProcessError(e, scope),
			"received_at":      e.ReceivedAt,
		})
	}
	httpx.OK(c, gin.H{"items": items, "total": total, "limit": f.Limit, "offset": f.Offset})
}

// idParam 取出并解析路径里的 id。
func idParam(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "id 须为整数")
		return 0, false
	}
	return id, true
}

// A platform replay may have used another tenant's current endpoint. Its
// diagnostic can contain that endpoint's URL or response body.
func callbackProcessError(e *callback.Event, scope *callback.TenantScope) string {
	if scope == nil {
		return e.ProcessError
	}
	switch e.ProcessStatus {
	case callback.StatusFailed:
		return "处理失败"
	case callback.StatusSkipped:
		return "已跳过处理"
	default:
		return ""
	}
}

func callbackNotFound(c *gin.Context, scope *callback.TenantScope) {
	if scope != nil {
		httpx.ErrorS(c, httpx.SubNotFound, "流水不存在")
		return
	}
	httpx.ErrorL(c, http.StatusNotFound, "流水不存在")
}

// getCallbackEvent returns the platform detail, including the full payload.
func (a *API) getCallbackEvent(c *gin.Context) { a.callbackDetail(c, nil) }

func (a *API) callbackDetail(c *gin.Context, scope *callback.TenantScope) {
	id, ok := idParam(c)
	if !ok {
		return
	}

	e, err := a.d.Registry.CallbackRepo().GetFiltered(c.Request.Context(), id, callback.ListFilter{Scope: scope})
	if err != nil {
		if errors.Is(err, callback.ErrEventNotFound) {
			callbackNotFound(c, scope)
			return
		}
		httpx.Fail(c, http.StatusInternalServerError, "获取流水详情失败", err)
		return
	}

	httpx.OK(c, gin.H{
		"id":               strconv.FormatInt(e.ID, 10),
		"source":           e.Source,
		"authorizer_appid": e.AuthorizerAppID,
		"info_type":        e.InfoType,
		"msg_type":         e.MsgType,
		"idempotency_key":  e.IdempotencyKey,
		"payload":          string(e.Payload),
		"process_status":   e.ProcessStatus,
		"process_error":    callbackProcessError(e, scope),
		"received_at":      e.ReceivedAt,
	})
}

// replayCallbackEvent 重放一条流水。
//
// 注意 authorized / updateauthorized 大概率会失败：它们携带的 authorization_code
// 只有约 10 分钟有效期。重放对 unauthorized 与 component_verify_ticket 才真正有用。
// 这一点前端要在按钮旁写清楚，否则会被当成 bug 报上来。
//
// **对事件下推特别有用**：业务消息没有那个 10 分钟时效问题。微信已直推一段时间，
// callback_event 里攒着一批落进「未注册/未配置」分支的业务消息 ——
// 下推配好之后这批可以直接回放补投给下游。
func (a *API) replayCallbackEvent(c *gin.Context) { a.replayEvent(c, nil) }

// Scope the audit only when the callback path and the stored message identify
// the same authorizer. Older messages may carry the appid only in the path.
func replayAuditAppID(e *callback.Event) string {
	if e.Source != callback.SourceAuthorizer || e.InfoType != "" {
		return ""
	}
	var message struct{ AuthorizerAppid string }
	if len(e.Payload) > 0 {
		if err := json.Unmarshal(e.Payload, &message); err != nil {
			return ""
		}
		if message.AuthorizerAppid != "" && message.AuthorizerAppid != e.AuthorizerAppID {
			return ""
		}
	}
	return e.AuthorizerAppID
}

func (a *API) replayEvent(c *gin.Context, scope *callback.TenantScope) {
	id, ok := idParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()

	// 先取流水、再取管线：查库不需要管线，这样在未初始化的实例上重放一个
	// 不存在的 id 会正确地回 404「流水不存在」，而不是 409「尚未初始化」——
	// 404 与 409 各归其位。
	oplog.SetDetail(c, map[string]any{"event_id": strconv.FormatInt(id, 10)})
	filter := callback.ListFilter{Scope: scope}
	var tid *int64
	if scope != nil {
		filter.AuthorizerAppID = c.Param("appid")
		tid = &scope.TenantID
	}
	e, err := a.d.Registry.CallbackRepo().GetFiltered(ctx, id, filter)
	if err != nil {
		if errors.Is(err, callback.ErrEventNotFound) {
			callbackNotFound(c, scope)
			return
		}
		httpx.Fail(c, http.StatusInternalServerError, "获取流水失败", err)
		return
	}
	// Payload reads keep the historical tenant. A platform replay is a new operation on the current authorizer.
	if scope == nil && a.d.Oplog != nil {
		oplog.SetTarget(c, a.authorizerAuditTarget(ctx, replayAuditAppID(e)))
	}
	if e.RawEncrypted == "" {
		httpx.ErrorS(c, httpx.SubReplayUnavailable, "该流水未保存原始密文，无法重放")
		return
	}

	// [重要] 必须区分「未初始化」与「服务端故障」。Components(ctx) 除了
	// ErrNotInitialized，还可能返回读库失败、或主密钥被轮换导致的装配失败。
	// 把三者一律映射成 409 且用 ErrorL（它不记日志）会让真实故障零线索，
	// 也违反本项目的约束「500 必须走 Fail 并传真实 err」。
	replayer, err := a.d.Registry.Replayer(ctx)
	if err != nil {
		if errors.Is(err, bootstrap.ErrNotInitialized) {
			httpx.ErrorS(c, httpx.SubReplayUnavailable, "系统尚未初始化，无法重放")
			return
		}
		httpx.Fail(c, http.StatusInternalServerError, "获取回调管线失败", err)
		return
	}

	// source 与 eventID 都来自刚读出来的这一行：前者让授权方的未注册报文能落到
	// 下推转发器（而不是直接返 ErrNoHandler），后者拼进投递上下文交给下游做去重。
	if !a.allowAuthorizerWrite(c) {
		return
	}
	if err := replayer.ReplayEvent(ctx, e, tid); err != nil {
		if scope != nil && errors.Is(err, callback.ErrTenantLocalReplay) {
			httpx.ErrorS(c, httpx.SubReplayUnavailable, "租户无法重放本地处理的回调")
			return
		}
		a.d.Logger.Error("adminapi: 重放失败", "event_id", id, "info_type", e.InfoType, "err", err)
		// 重放失败要把原因写回流水，否则界面上看不出这次重放做了什么。
		if markErr := a.d.Registry.CallbackRepo().MarkProcessed(
			ctx, e.ID, callback.StatusFailed, err.Error()); markErr != nil {
			a.d.Logger.Error("adminapi: 标记重放失败状态出错", "err", markErr)
		}
		message := "重放失败，详情见流水的处理错误"
		if scope != nil {
			message = "重放失败，请联系平台排查"
		}
		httpx.ErrorS(c, httpx.SubReplayUnavailable, message)
		return
	}

	if err := a.d.Registry.CallbackRepo().MarkProcessed(
		ctx, e.ID, callback.StatusSucceeded, ""); err != nil {
		a.d.Logger.Error("adminapi: 标记重放成功状态出错", "err", err)
	}
	a.d.Logger.Info("adminapi: 重放成功",
		"event_id", id, "info_type", e.InfoType, "operator", adminsession.Subject(c))
	httpx.OK(c, gin.H{"replayed": true})
}
