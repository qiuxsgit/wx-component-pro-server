package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpdev"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type SubscribeService interface {
	SubscribeCategories(context.Context, string) (wxopen.SubscribeList[wxopen.SubscribeCategory], error)
	PublicTemplates(context.Context, string, int, int, int) (wxopen.SubscribeList[wxopen.PublicTemplate], error)
	TemplateKeywords(context.Context, string, string) (wxopen.SubscribeList[wxopen.TemplateKeyword], error)
	SubscribeTemplates(context.Context, string) (wxopen.SubscribeList[wxopen.SubscribeTemplate], error)
	AddSubscribeTemplate(context.Context, string, mpdev.AddSubscribeInput, func() error) (mpdev.SubscribeTemplateID, error)
	DeleteSubscribeTemplate(context.Context, string, mpdev.SubscribeTemplateID, func() error) error
	SendSubscribeMessage(context.Context, string, mpdev.SubscribeMessage, func() error) (mpdev.MessageResult, error)
}

func (a *API) subscribeRoutes(member tenantperm.Key, userID func(*gin.Context) int64, recheck func(*gin.Context, tenantperm.Key) error) []AuthorizerRoute {
	var routes []AuthorizerRoute
	add := func(method, path string, perm tenantperm.Key) {
		routes = append(routes, AuthorizerRoute{method, "/subscribe-messages" + path, perm, func(c *gin.Context) {
			if member != "" && method == http.MethodPost && c.GetHeader("X-Workspace-Request") != "1" {
				httpx.ErrorL(c, http.StatusBadRequest, "请从工作台提交订阅消息操作")
				return
			}
			svc, app, ok := a.mpService(c)
			if !ok {
				return
			}
			ctx := c.Request.Context()
			raw := c.Query("tenant_id")
			actor := adminsession.UserID(c)
			target := a.d.Tenants.PlatformMessageTarget
			if member != "" {
				raw = c.Param("tid")
				actor = userID(c)
				target = a.d.Tenants.MemberMessageTarget
			}
			tid, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || tid <= 0 {
				httpx.ErrorL(c, 400, "请指定当前工作空间")
				return
			}
			snapshot, err := target(ctx, tid, actor, app)
			if err != nil {
				httpx.ErrorS(c, httpx.SubForbidden, "请核对小程序授权、工作空间归属及账号权限")
				return
			}
			oplog.SetTarget(c, oplog.Target{TenantID: &tid, AppID: app})
			check := func() error {
				if member != "" && recheck(c, perm) != nil {
					return tenant.ErrForbidden
				}
				current, err := target(ctx, tid, actor, app)
				if err != nil || current.Ownership != snapshot.Ownership {
					return tenant.ErrForbidden
				}
				return nil
			}
			data, err := subscribeOperation(c, svc, app, path, check)
			if err != nil {
				code, msg := SubscribeFailure(err)
				httpx.ErrorS(c, code, msg)
				return
			}
			httpx.OK(c, data)
		}})
	}
	add("GET", "/categories", member)
	add("GET", "/public-templates", member)
	add("GET", "/keywords", member)
	add("GET", "/templates", member)
	add("POST", "/templates", tenantperm.MPSubscribeManage)
	add("POST", "/templates/delete", tenantperm.MPSubscribeManage)
	add("POST", "/test-send", tenantperm.MPSubscribeSend)
	return routes
}

func subscribeOperation(c *gin.Context, svc SubscribeService, app, path string, check func() error) (any, error) {
	ctx := c.Request.Context()
	if c.Request.Method == http.MethodGet {
		switch path {
		case "/categories":
			return svc.SubscribeCategories(ctx, app)
		case "/keywords":
			return svc.TemplateKeywords(ctx, app, c.Query("tid"))
		case "/public-templates":
			category, e1 := strconv.Atoi(c.Query("category_id"))
			start, e2 := strconv.Atoi(c.DefaultQuery("start", "0"))
			limit, e3 := strconv.Atoi(c.DefaultQuery("limit", "20"))
			if e1 != nil || e2 != nil || e3 != nil {
				return nil, mpdev.ErrSubscribeInput
			}
			return svc.PublicTemplates(ctx, app, category, start, limit)
		case "/templates":
			return svc.SubscribeTemplates(ctx, app)
		}
	}
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	valid := func(in any) bool { return decoder.Decode(in) == nil && decoder.Decode(new(any)) == io.EOF }
	switch path {
	case "/templates":
		var in mpdev.AddSubscribeInput
		if !valid(&in) {
			return nil, mpdev.ErrSubscribeInput
		}
		result, err := svc.AddSubscribeTemplate(ctx, app, in, check)
		subscribeAudit(c, "add", result.TemplateID, err)
		return result, err
	case "/templates/delete":
		var in mpdev.SubscribeTemplateID
		if !valid(&in) {
			return nil, mpdev.ErrSubscribeInput
		}
		err := svc.DeleteSubscribeTemplate(ctx, app, in, check)
		subscribeAudit(c, "delete", in.TemplateID, err)
		return nil, err
	case "/test-send":
		var in mpdev.SubscribeMessage
		if !valid(&in) {
			return nil, mpdev.ErrSubscribeInput
		}
		result, err := svc.SendSubscribeMessage(ctx, app, in, check)
		subscribeAudit(c, "test_send", in.TemplateID, err)
		return result, err
	}
	return nil, mpdev.ErrSubscribeInput
}

func subscribeAudit(c *gin.Context, operation, id string, err error) {
	detail := map[string]any{"kind": "mp_subscribe", "operation": operation, "result": "accepted"}
	if id != "" && !errors.Is(err, mpdev.ErrSubscribeInput) {
		detail["template_id"] = id
	}
	if err != nil {
		detail["result"] = "rejected"
		if errors.Is(err, mpdev.ErrMessageResultUnknown) {
			detail["result"] = "unknown"
		}
		var api *wxopen.APIError
		if errors.As(err, &api) {
			detail["errcode"] = api.ErrCode
		}
	}
	oplog.SetDetail(c, detail)
}

// SubscribeFailure 供测试和签名代发共用，不透传微信 errmsg。
func SubscribeFailure(err error) (int, string) {
	var api *wxopen.APIError
	switch {
	case errors.Is(err, mpdev.ErrSubscribeInput):
		return 40000, mpdev.ErrSubscribeInput.Error()
	case errors.Is(err, mpdev.ErrMessageResultUnknown):
		return httpx.SubMessageResultUnknown, mpdev.ErrMessageResultUnknown.Error()
	case errors.Is(err, tenant.ErrForbidden), errors.Is(err, tenant.ErrNotFound):
		return httpx.SubForbidden, "账号归属或操作权限已变更，请刷新"
	case errors.Is(err, mpdev.ErrNotMiniProgram):
		return httpx.SubNotMiniProgram, "该账号不是小程序"
	case errors.Is(err, authorizer.ErrNeedReauth), errors.Is(err, authorizer.ErrNotFound):
		return httpx.SubNeedReauth, "请确认账号授权有效"
	case errors.Is(err, mpdev.ErrAuditCategoryPermission):
		return httpx.SubForbidden, mpdev.ErrAuditCategoryPermission.Error()
	case errors.As(err, &api):
		hint := "请核对账号授权、模板及参数"
		switch api.ErrCode {
		case 43101:
			hint = "用户未订阅或订阅次数已用尽"
		case 45009, 45011:
			hint = "微信接口已限频，请稍后再试"
		case 40037:
			hint = "请核对当前账号的模板 ID"
		case 40003:
			hint = "请核对收件人是否属于当前小程序"
		case 47003:
			hint = "请核对模板字段和内容格式"
		}
		return httpx.SubWechatAPIError, fmt.Sprintf("微信拒绝请求（%d），%s", api.ErrCode, hint)
	default:
		return 50200, "无法获取订阅消息服务，请稍后再试"
	}
}
