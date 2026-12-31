// Package opsapi 暴露 /ops 运维接口，供外部定时任务调用。
//
// [重要] 为什么单开一组而不挂进 /inner：/inner 是**只读取数**的业务口，无鉴权、
// 靠网络隔离；本组是**写删**口。把 prune 挂进 /inner 意味着任何能触达内网的东西都能
// 抹掉审计数据 —— 而审计数据的价值恰恰在于不能被随意抹掉。
//
// 本组用标准信封（code:200），与 /inner 的 code:0 不同：它是运维口，不是
// 给下游业务服务的契约。
package opsapi

import (
	"context"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/imagejob"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oaclient"
)

// 分批删除的参数。
//
// batchSize 小是为了不长时间持锁：token_audit 是全库最大的表，一条 DELETE 删掉
// 30 天前的全部数据会长时间锁住范围。maxRows 是单次调用的安全阀 ——
// 一次删太多同样会把从库延迟拉起来，没删完就下次接着删。
const (
	pruneBatchSize = 1000
	pruneMaxRows   = 1_000_000
)

// 保留天数的合法区间。下界 1 是因为「删掉今天以前的全部」已是最激进的合理操作；
// 上界 3650（十年）纯粹是防手滑打错数量级。
const (
	minPruneDays = 1
	maxPruneDays = 3650
)

// AuditPruner 是本组需要的清理能力。
type AuditPruner interface {
	Prune(ctx context.Context, before time.Time, batchSize, maxRows int) (int, bool, error)
}

// Deps 是 opsapi 的依赖。
type Deps struct {
	// Token 是共享密钥，与请求头 X-Ops-Token 比对。
	// **为空时整组不注册**，见 router 的注释。
	Token string
	// TokenAudit 是令牌审计流水的清理入口。
	TokenAudit     AuditPruner
	Logger         *slog.Logger
	RunPublishDue  func(context.Context) (oaclient.PublishStats, error)
	ImageReconcile func(context.Context, int) (imagejob.Stats, error)
}

// API 持有 /ops 组的处理器。
type API struct{ d Deps }

// New 构造 API。
func New(d Deps) *API { return &API{d: d} }

// TokenHeader 是运维接口的鉴权头。
const TokenHeader = "X-Ops-Token"

// Register 把路由挂到给定分组上，并在最前挂鉴权。
func (a *API) Register(g *gin.RouterGroup) {
	g.Use(a.requireToken())
	g.POST("/token-audit/prune", a.pruneTokenAudit)
	if a.d.RunPublishDue != nil {
		g.POST("/official-publish-jobs/run-due", func(c *gin.Context) {
			stats, err := a.d.RunPublishDue(c.Request.Context())
			if err != nil {
				httpx.Fail(c, http.StatusBadGateway, "公众号定时发布扫描失败", err)
				return
			}
			httpx.OK(c, stats)
		})
	}
	if a.d.ImageReconcile != nil {
		g.POST("/official-image-jobs/reconcile", a.reconcileImages)
	}
}

// requireToken 校验 X-Ops-Token。
//
// [重要] 用 subtle.ConstantTimeCompare 而非 == ：字符串比较会在第一个不同的字节
// 处短路，逐字节试探即可把密钥问出来。
//
// 失败时**只记 IP 与 request_id，绝不记收到的 token 正文** —— 那要么是真密钥
// （写进日志等于泄露），要么是攻击者的输入（写进去只是给日志投毒）。
func (a *API) requireToken() gin.HandlerFunc {
	want := []byte(a.d.Token)
	return func(c *gin.Context) {
		got := []byte(c.GetHeader(TokenHeader))
		if len(want) == 0 || subtle.ConstantTimeCompare(got, want) != 1 {
			a.d.Logger.Warn("opsapi: 鉴权失败",
				"ip", c.ClientIP(), "request_id", httpx.RequestID(c), "path", c.Request.URL.Path)
			httpx.ErrorL(c, http.StatusUnauthorized, "无效的运维令牌")
			c.Abort()
			return
		}
		c.Next()
	}
}

// pruneTokenAudit 删除 days 天前的令牌审计流水。
//
// days **必传、无默认值**：这是删数据的接口，保留期应该写在定时任务的配置里
// 让人一眼看见，而不是藏进服务端默认值。
func (a *API) pruneTokenAudit(c *gin.Context) {
	days, ok := pruneDays(c)
	if !ok {
		return
	}

	before := time.Now().AddDate(0, 0, -days)
	deleted, truncated, err := a.d.TokenAudit.Prune(c.Request.Context(), before, pruneBatchSize, pruneMaxRows)
	if err != nil {
		// 已删的批次不回滚：按时间删本就是幂等的，重跑一次即可。
		// deleted 照样回给调用方 —— 定时任务的日志里能看出这次删到哪儿了。
		a.d.Logger.Error("opsapi: 清理令牌审计流水失败",
			"days", days, "deleted", deleted, "request_id", httpx.RequestID(c), "err", err)
		httpx.Fail(c, http.StatusInternalServerError, "清理令牌审计流水失败", err)
		return
	}

	a.d.Logger.Info("opsapi: 已清理令牌审计流水",
		"days", days, "before", before, "deleted", deleted, "truncated", truncated)
	httpx.OK(c, gin.H{"deleted": deleted, "truncated": truncated, "before": before})
}

// pruneDays 取出并校验 days。支持 query 与 JSON body 两种传法 ——
// 定时任务平台各有各的习惯，两种都收比逼着对方改造更省事。
func pruneDays(c *gin.Context) (int, bool) {
	raw := c.Query("days")
	if raw == "" {
		var body struct {
			Days *int `json:"days"`
		}
		// 绑定失败不单独报错：无 body 与坏 body 最终都落到下面「days 必传」那一句，
		// 对调用方来说信息是一样的。
		if err := c.ShouldBindJSON(&body); err == nil && body.Days != nil {
			raw = strconv.Itoa(*body.Days)
		}
	}
	if raw == "" {
		httpx.ErrorL(c, http.StatusBadRequest, "days 必传（保留天数），不设默认值")
		return 0, false
	}

	days, err := strconv.Atoi(raw)
	if err != nil || days < minPruneDays || days > maxPruneDays {
		httpx.ErrorL(c, http.StatusBadRequest,
			"days 须为 "+strconv.Itoa(minPruneDays)+"-"+strconv.Itoa(maxPruneDays)+" 的整数")
		return 0, false
	}
	return days, true
}
