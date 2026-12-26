// Package upstreamerr maps WeChat operations to standard HTTP envelopes.
package upstreamerr

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/bootstrap"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/component"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

// MPFail 把业务错误映射成信封码。
//
// [重要] 微信上游错误原文不外传（设计 §12）：只有 *wxopen.APIError（仅含
// errcode + errmsg，不含凭据）才回传给前端；其它错误只记服务端日志，对外给通用文案。
// 这条约束与 /inner 的既有做法一致，不要在这里放宽。
func MPFail(c *gin.Context, err error) {
	var apiErr *wxopen.APIError
	switch {
	case errors.Is(err, mpdev.ErrCommitSave):
		httpx.ErrorL(c, http.StatusConflict, mpdev.ErrCommitSave.Error())
	case errors.Is(err, mpdev.ErrApprovalChanged), errors.Is(err, mpdev.ErrReleaseSave):
		httpx.ErrorL(c, http.StatusConflict, err.Error())
	case errors.Is(err, mpdev.ErrVersionChanged):
		httpx.ErrorL(c, http.StatusConflict, mpdev.ErrVersionChanged.Error())
	case errors.Is(err, mpdev.ErrVersionBusy):
		httpx.ErrorL(c, http.StatusConflict, mpdev.ErrVersionBusy.Error())
	case errors.Is(err, mpdev.ErrCategoryPermission), errors.Is(err, mpdev.ErrAuditCategoryPermission):
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
	case errors.Is(err, mpdev.ErrNotMiniProgram):
		// 公众号访问小程序端点：400 而不是静默返回空（设计 §10）。
		httpx.ErrorS(c, httpx.SubNotMiniProgram, "该授权方不是小程序，没有代小程序开发能力")
	case errors.Is(err, mpdev.ErrNoTrialVersion):
		httpx.ErrorS(c, httpx.SubNoTrialVersion, "尚未上传过代码，没有可提审的体验版")
	case errors.Is(err, mpdev.ErrAuditInProgress):
		httpx.ErrorS(c, httpx.SubAuditInProgress, "已有进行中的审核，请先等待结果或撤回")
	case errors.Is(err, mpdev.ErrNoAuditing):
		httpx.ErrorS(c, httpx.SubNoAuditing, "当前没有进行中的审核")
	case errors.Is(err, mpdev.ErrNoApprovedVersion):
		httpx.ErrorS(c, httpx.SubNoApprovedVersion, "没有审核通过待发布的版本")
	case errors.Is(err, bootstrap.ErrNotInitialized):
		httpx.ErrorS(c, httpx.SubNotInitialized, "系统尚未初始化，请先完成初始化")
	case errors.As(err, &apiErr):
		// 微信明确回答了，只是答案是否定的。把 errcode 带出去 ——
		// 没有它，"提审失败"这四个字在微信侧几十种拒绝理由面前毫无用处。
		httpx.ErrorS(c, httpx.SubWechatAPIError,
			"微信接口返回错误："+strconv.Itoa(apiErr.ErrCode)+" "+apiErr.ErrMsg)
	default:
		httpx.Fail(c, http.StatusInternalServerError, "操作失败", err)
	}
}

// subInternal 表示意外失败，由 httpx.Fail 记录原始错误。
const subInternal = http.StatusInternalServerError * 100

// TokenFailStatus 把作废重取路径上的错误翻译成 (子码, 人可读原因)。HTTP 语义码是 subCode/100。
//
// 这条路径的错误信息比别处更要紧：作废是先清后取，取不出来时旧值已经没了，
// 所以每一支都要回答「现在该等什么、该做什么」，而不只是说一句失败。
//
// [重要] 抽成独立函数是因为它有两个消费者：写响应的 tokenFail，与写审计的
// recordForceRefresh。各写一遍必然漂移，而漂移的结果是审计里的 result_code
// 与调用方实际收到的状态码对不上——那会让整张表在排障时不可信。
func TokenFailStatus(err error) (int, string) {
	var apiErr *wxopen.APIError
	switch {
	case errors.Is(err, component.ErrTicketNotReady):
		return httpx.SubTicketNotReady,
			"尚未收到 component_verify_ticket，签不出服务商令牌；微信每 10 分钟推送一次，请稍后重试"
	case errors.Is(err, authorizer.ErrNeedReauth):
		return httpx.SubNeedReauth,
			"本地缺少该授权方的 refresh_token，无法取号，需商户重新授权"
	case errors.Is(err, bootstrap.ErrNotInitialized):
		return httpx.SubNotInitialized, "系统尚未初始化，请先完成初始化"
	case errors.As(err, &apiErr):
		// 微信明确回答了，只是答案是否定的。把 errcode 带出去 ——
		// 没有它，"刷新失败"四个字在微信侧几十种拒绝理由面前毫无用处。
		return httpx.SubWechatAPIError,
			"微信接口返回错误：" + strconv.Itoa(apiErr.ErrCode) + " " + apiErr.ErrMsg
	default:
		return subInternal, ""
	}
}

// TokenFail 把作废重取路径上的错误写成响应。形状对齐 mp.go 的 mpFail。
func TokenFail(c *gin.Context, msg string, err error) {
	subCode, reason := TokenFailStatus(err)
	if subCode == subInternal {
		// 500 必须带上真实 err 交给 httpx.Fail 记 Error 日志（含 request_id）。
		httpx.Fail(c, http.StatusInternalServerError, msg, err)
		return
	}
	httpx.ErrorS(c, subCode, reason)
}
