package adminapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tokenaudit"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/upstreamerr"
)

// tokens.go 收「令牌」这一个主题：两个人工作废重取端点，外加令牌申请审计流水的列表。
//
// 单独成文件而不是分别塞进 platform.go 与 authorizers.go：两个作废端点共用同一套
// 错误分流，拆开挂会让 tokenFail 的两个调用方隔着一整个文件，日后各自漂移。
// 审计列表放在一起，是因为它与那两个端点是同一件事的两面——一个产生流水，一个看流水。
func (a *API) registerTokens(g *gin.RouterGroup) {
	a.write(g, http.MethodPost, "/platform/component-token/refresh", oplog.ActionPlatformComponentTokenRefresh, a.refreshComponentToken)
	a.write(g, http.MethodPost, "/authorizers/:appid/token/refresh", string(tenantperm.TokenRefresh), a.refreshAuthorizerToken)
	g.GET("/token-audit", a.listTokenAudit)
}

// refreshComponentToken 作废服务商令牌并立即重新取号。
//
// [重要] 为什么需要人工入口：40001/42001/40014 自愈只在本服务真去调了微信并被拒
// 之后才触发。缓存里躺着一个已被微信判定失效的 component_access_token 时，
// 本服务自己不一定会撞上它（典型场景是它主要被下游拿去用），于是坏值能一直
// 待到过期为止 —— 最长两小时。这个端点是不等业务先失败就能主动清掉它的唯一入口。
//
// 响应只有过期时刻。令牌本身在 Registry 那层的签名里就拿不到，不是靠这里记得别写。
func (a *API) refreshComponentToken(c *gin.Context) {
	expiresAt, err := a.d.Registry.ForceRefreshComponentToken(c.Request.Context())
	// 留痕在分流之前：失败的作废尝试同样要进审计。
	// 「有人反复来作废某个令牌」与「作废成功了」一样值得看见。
	a.recordForceRefresh(c, tokenaudit.TokenComponent, a.d.Registry.ComponentAppID(), err)
	if err != nil {
		upstreamerr.TokenFail(c, "刷新服务商令牌失败", err)
		return
	}
	a.d.Logger.Info("adminapi: 服务商令牌已人工刷新",
		"expires_at", expiresAt, "operator", adminsession.Subject(c))
	httpx.OK(c, gin.H{"expires_at": expiresAt})
}

// refreshAuthorizerToken 作废某授权方的令牌并立即重新取号。
func (a *API) refreshAuthorizerToken(c *gin.Context) {
	a.refreshAuthorizer(c, true)
}

func (h TenantAuthorizers) refreshToken(c *gin.Context) {
	h.api.refreshAuthorizer(c, false)
}

func (a *API) refreshAuthorizer(c *gin.Context, admin bool) {
	appID, ok := appIDParam(c)
	if !ok {
		return
	}

	if !a.allowAuthorizerWrite(c) {
		return
	}
	expiresAt, err := a.d.Registry.ForceRefreshAuthorizerToken(c.Request.Context(), appID)
	if admin {
		a.recordForceRefresh(c, tokenaudit.TokenAuthorizer, appID, err)
	}
	if err != nil {
		upstreamerr.TokenFail(c, "刷新授权方令牌失败", err)
		return
	}
	if admin {
		a.d.Logger.Info("adminapi: 授权方令牌已人工刷新",
			"appid", appID, "expires_at", expiresAt, "operator", adminsession.Subject(c))
	}
	httpx.OK(c, gin.H{"expires_at": expiresAt})
}

// recordForceRefresh 把一次人工作废重取记进审计。err 为 nil 即成功。
//
// caller 取管理员会话的用户名 —— 这是四个采集点里「谁」最确凿的一个：
// /inner 那两个靠下游自报家门，这里是本服务自己签发的会话。
func (a *API) recordForceRefresh(c *gin.Context, kind tokenaudit.TokenKind, appID string, err error) {
	rec := tokenaudit.Record{
		Caller:      adminsession.Subject(c),
		CallerKind:  tokenaudit.CallerAdmin,
		ClientIP:    c.ClientIP(),
		UserAgent:   c.Request.UserAgent(),
		TokenKind:   kind,
		TargetAppID: appID,
		Action:      tokenaudit.ActionForceRefresh,
		RequestID:   httpx.RequestID(c),
	}
	if err != nil {
		subCode, reason := upstreamerr.TokenFailStatus(err)
		rec.ResultCode = subCode / 100
		if reason == "" {
			// 500 那一支没有面向用户的话术，审计里退回错误原文 ——
			// 这张表只有管理员看得到，不写就等于丢了排障线索。
			reason = err.Error()
		}
		rec.FailReason = reason
	}
	a.audit().Record(rec)
}

// defaultAuditWindow 是审计列表不传时间段时的默认回看窗口。
//
// [重要] 与 /platform/callback-events 刻意不一致：那个端点不传时间段就是查全表。
// token_audit 是全库增长最快的表（下游每取一次令牌就是一行），无时间下界的
// offset 深翻页就是全表扫。**不要"顺手统一"掉这条默认值。**
const defaultAuditWindow = 24 * time.Hour

// listTokenAudit 分页查询令牌申请审计流水。
func (a *API) listTokenAudit(c *gin.Context) {
	f := tokenaudit.ListFilter{
		Caller:      c.Query("caller"),
		TargetAppID: c.Query("target_appid"),
		Limit:       clampInt(c.Query("limit"), defaultPageSize, 1, maxPageSize),
		Offset:      clampInt(c.Query("offset"), 0, 0, 1<<20),
	}
	if f.TargetAppID != "" && !appIDPattern.MatchString(f.TargetAppID) {
		httpx.ErrorL(c, http.StatusBadRequest, "target_appid 格式不合法")
		return
	}

	if raw := c.Query("token_kind"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < int(tokenaudit.TokenComponent) || n > int(tokenaudit.TokenAuthorizer) {
			httpx.ErrorL(c, http.StatusBadRequest, "token_kind 须为 1/2")
			return
		}
		k := tokenaudit.TokenKind(n)
		f.TokenKind = &k
	}

	if raw := c.Query("action"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < int(tokenaudit.ActionIssue) || n > int(tokenaudit.ActionFetch) {
			httpx.ErrorL(c, http.StatusBadRequest, "action 须为 1/2/3")
			return
		}
		act := tokenaudit.Action(n)
		f.Action = &act
	}

	// result 只分成败两档，刻意不让调用方按具体 result_code 筛：
	// 那些码分属三套命名空间（/inner 的 1001-1004、管理端的 HTTP 码、取号失败的 1），
	// 暴露出去等于把这个实现细节焊进前端。
	if raw := c.Query("result"); raw != "" {
		switch raw {
		case "ok":
			no := false
			f.OnlyFailed = &no
		case "failed":
			yes := true
			f.OnlyFailed = &yes
		default:
			httpx.ErrorL(c, http.StatusBadRequest, "result 须为 ok/failed")
			return
		}
	}

	start, end, ok := auditTimeRange(c)
	if !ok {
		return
	}
	f.Start, f.End = start, end

	ctx := c.Request.Context()
	repo := a.d.Registry.TokenAuditRepo()

	rows, err := repo.List(ctx, f)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "获取令牌流水失败", err)
		return
	}
	total, err := repo.CountByFilter(ctx, f)
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "统计令牌流水失败", err)
		return
	}

	items := make([]gin.H, 0, len(rows))
	for _, it := range rows {
		items = append(items, gin.H{
			"id":           strconv.FormatInt(it.ID, 10), // 字符串：BIGINT 超出 JS 安全整数范围
			"caller":       it.Caller,
			"caller_kind":  it.CallerKind,
			"client_ip":    it.ClientIP,
			"user_agent":   it.UserAgent,
			"token_kind":   it.TokenKind,
			"target_appid": it.TargetAppID,
			"action":       it.Action,
			"result_code":  it.ResultCode,
			"fail_reason":  it.FailReason,
			"request_id":   it.RequestID,
			"created_at":   it.CreatedAt,
		})
	}
	httpx.OK(c, gin.H{
		"items": items, "total": total, "limit": f.Limit, "offset": f.Offset,
		// 把生效的时间段回给前端：它有默认值，不回的话界面没法告诉用户「你现在看的是哪一段」。
		"start": start, "end": end,
	})
}

// auditTimeRange 解析 start/end 并补默认值。两者都是 RFC3339。
//
// 默认语义：end 缺省为「现在」，start 缺省为 end 往前 defaultAuditWindow。
// 即便只传了 end，也仍然给一个 24 小时的下界 —— 见 defaultAuditWindow 的注释，
// 无下界的深翻页在这张表上是全表扫。
func auditTimeRange(c *gin.Context) (time.Time, time.Time, bool) {
	end := time.Now()
	if raw := c.Query("end"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			httpx.ErrorL(c, http.StatusBadRequest, "end 须为 RFC3339 时间")
			return time.Time{}, time.Time{}, false
		}
		end = t
	}

	start := end.Add(-defaultAuditWindow)
	if raw := c.Query("start"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			httpx.ErrorL(c, http.StatusBadRequest, "start 须为 RFC3339 时间")
			return time.Time{}, time.Time{}, false
		}
		start = t
	}

	if !start.Before(end) {
		httpx.ErrorL(c, http.StatusBadRequest, "start 须早于 end")
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}
