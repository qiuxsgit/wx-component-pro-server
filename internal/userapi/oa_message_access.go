package userapi

import (
	"context"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"github.com/gin-gonic/gin"
)

type OAMessageStore interface {
	CheckMessageAdmin(context.Context, int64) error
	CheckMessageKeyID(context.Context, int64, int64, string, string) error
	CheckKeyAction(context.Context, int64, int64, string, tenant.KeyAction) error
	ListMessageTargets(context.Context, int64, int64) ([]tenant.MessageTarget, error)
	ListPlatformMessageTargets(context.Context, int64, int64) ([]tenant.MessageTarget, error)
	CheckMessageTarget(context.Context, int64, int64, string, string) error
	CheckPlatformMessageTarget(context.Context, int64, int64, string, string) error
	CheckKeyMessageTarget(context.Context, int64, int64, string, string) error
}

type oaMessageGrant struct {
	oaSessionRequest
	Source    string `json:"source"`
	ActorID   string `json:"actor_id"`
	Kind      string `json:"kind"`
	Action    string `json:"action"`
	Target    string `json:"target_appid"`
	Ownership string `json:"target_ownership"`
}

func (in oaMessageGrant) permission() tenantperm.Key {
	manage, send := tenantperm.OASubscribeManage, tenantperm.OASubscribeSend
	switch in.Kind {
	case "oa_template":
		manage, send = tenantperm.OATemplateManage, tenantperm.OATemplateSend
	case "oa_subscribe":
		switch in.Action {
		case "categories", "public-templates", "keywords":
			return PermMember
		}
	default:
		return ""
	}
	switch in.Action {
	case "templates":
		return PermMember
	case "targets", "send":
		return send
	case "add", "delete":
		return manage
	}
	return ""
}

func (a *API) oaMessageAccess(c *gin.Context) {
	var in oaMessageGrant
	if !a.readOARequest(c, &in) {
		return
	}
	tid, ok := positiveID(in.TenantID)
	actor, valid := positiveID(in.ActorID)
	perm := in.permission()
	if !ok || !valid || perm == "" || in.Binding == "" || a.deps.OA.Messages == nil ||
		(in.Source == "session") != (in.Session != "") || (in.Target == "") != (in.Ownership == "") || in.Target != "" && in.Action != "send" {
		fail(c, tenant.ErrForbidden)
		return
	}
	in.Capability = "operations"
	_, profile, err := a.checkOAAccount(c.Request.Context(), in.oaScope)
	if err != nil {
		fail(c, err)
		return
	}
	targets, err := a.checkMessageActor(c, in, tid, actor, perm)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"service_account": profile.ServiceType == 2, "verified": oaVerified(profile), "func_ids": profile.FuncIDs, "targets": targets})
}

func (a *API) checkMessageActor(c *gin.Context, in oaMessageGrant, tid, actor int64, perm tenantperm.Key) ([]tenant.MessageTarget, error) {
	ctx, store := c.Request.Context(), a.deps.OA.Messages
	switch in.Source {
	case "session":
		if _, err := a.resolveOAOperator(c, in.oaSessionRequest); err != nil {
			return nil, err
		}
		if currentUser(c).ID != actor {
			return nil, tenant.ErrForbidden
		}
		role := currentMembership(c).Role
		if perm != PermMember && role != tenantperm.RoleOwner {
			allowed, err := a.deps.Management.HasPermission(ctx, tid, role, perm)
			if err != nil {
				return nil, err
			}
			if !allowed {
				return nil, tenant.ErrForbidden
			}
		}
		if in.Action == "targets" {
			return store.ListMessageTargets(ctx, tid, actor)
		}
		if in.Target != "" {
			return nil, store.CheckMessageTarget(ctx, tid, actor, in.Target, in.Ownership)
		}
	case "admin":
		if err := store.CheckMessageAdmin(ctx, actor); err != nil {
			return nil, err
		}
		if in.Action == "targets" {
			return store.ListPlatformMessageTargets(ctx, tid, actor)
		}
		if in.Target != "" {
			return nil, store.CheckPlatformMessageTarget(ctx, tid, actor, in.Target, in.Ownership)
		}
	case "access_key":
		if in.Action != "send" {
			return nil, tenant.ErrForbidden
		}
		if err := store.CheckMessageKeyID(ctx, tid, actor, in.AppID, in.Kind); err != nil {
			return nil, err
		}
		if in.Target != "" {
			if err := store.CheckKeyAction(ctx, tid, actor, in.Target, tenant.KeyMessageTarget); err != nil {
				return nil, err
			}
			return nil, store.CheckKeyMessageTarget(ctx, tid, actor, in.Target, in.Ownership)
		}
	default:
		return nil, tenant.ErrForbidden
	}
	return nil, nil
}
