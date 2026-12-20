package userapi

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type OwnershipStore interface {
	TenantOf(context.Context, string) (*int64, error)
}

type LogStore interface {
	oplog.Writer
	List(context.Context, int64, oplog.Filter) ([]oplog.Record, int, error)
}

type ManagementStore interface {
	Get(context.Context, int64) (*tenant.Tenant, error)
	GetMember(context.Context, int64, int64) (*tenant.Member, error)
	HasMemberAuthorizer(context.Context, int64, int64, string) (bool, error)
	HasPermission(context.Context, int64, tenantperm.Role, tenantperm.Key) (bool, error)
	UpdateName(context.Context, int64, string) error
	Delete(context.Context, int64, int64) error
	TransferOwner(context.Context, int64, int64, int64) error
	Leave(context.Context, int64, int64) error
	ListMembers(context.Context, int64) ([]tenant.Member, error)
	SetMemberRole(context.Context, int64, int64, int64, tenantperm.Role) error
	RemoveMember(context.Context, int64, int64, int64) error
	ListInvitations(context.Context, int64) ([]tenant.Invitation, error)
	ListPendingInvitations(context.Context, string) ([]tenant.Invitation, error)
	Invite(context.Context, int64, int64, string, tenantperm.Role) (*tenant.Invitation, error)
	RespondInvitation(context.Context, int64, int64, string, bool) (*tenant.Invitation, error)
	RevokeInvitation(context.Context, int64, int64, int64) error
	ListMemberAuthorizers(context.Context, int64, int64) ([]string, error)
	ReplaceMemberAuthorizers(context.Context, int64, int64, []string) error
	RolePermissions(context.Context, int64, tenantperm.Role) ([]tenantperm.Key, error)
	ReplaceRolePermissionsAsOwner(context.Context, int64, int64, tenantperm.Role, []tenantperm.Key) error
}

const (
	skipAuthAudit = "-"

	PermMember tenantperm.Key = "member"
	PermOwner  tenantperm.Key = "owner"
	PermCustom tenantperm.Key = "custom"
)

type routeSpec struct {
	Method, Path string
	Perm         tenantperm.Key
	Action       string
}

func (a *API) reg(g *gin.RouterGroup, method, path string, perm tenantperm.Key, action string, h gin.HandlerFunc) {
	if _, ok := tenantperm.Lookup(perm); !ok && perm != PermMember && perm != PermOwner && perm != PermCustom {
		panic("unknown tenant route permission: " + string(perm))
	}
	if action == skipAuthAudit {
		switch method + " " + path {
		case "POST /auth/sms-code", "POST /auth/login/sms", "POST /auth/login/password", "POST /auth/logout",
			"POST /auth/phone/sms-code", "POST /auth/phone/verify":
		default:
			panic("audit exemption is restricted to SMS, login and logout")
		}
	}
	if method != http.MethodGet && action == "" {
		if _, ok := tenantperm.Lookup(perm); !ok {
			panic("missing tenant route audit action")
		}
		action = string(perm)
	}
	a.routes = append(a.routes, routeSpec{method, path, perm, action})
	handlers := a.audited(action)
	parts := strings.Split(path, "/")
	if slices.Contains(parts, ":tid") {
		handlers = append(handlers, a.scope(perm, slices.Contains(parts, ":appid")))
	}
	handlers = append(handlers, h)
	g.Handle(method, path, handlers...)
	if a.oaRoutes != nil && oaOperationRoute(method, path) {
		a.oaRoutes.Handle(method, path, handlers...)
	}
}

func tenantActor(u *account.Account) oplog.Actor {
	return oplog.Actor{Type: oplog.ActorTenant, ID: u.ID, Name: account.MaskPhone(u.Phone)}
}

func (a *API) audited(action string) []gin.HandlerFunc {
	if a.deps.Oplog == nil || action == "" || action == skipAuthAudit {
		return nil
	}
	return []gin.HandlerFunc{oplog.Middleware(a.deps.Oplog, action, func(c *gin.Context) (oplog.Actor, oplog.Target) {
		if u, ok := c.Get(userKey); ok {
			return tenantActor(u.(*account.Account)), oplog.Target{}
		}
		return oplog.Actor{}, oplog.Target{}
	}, a.deps.Logger)}
}

func positiveID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0 && s[0] != '+'
}

func currentMembership(c *gin.Context) *tenant.Membership {
	return c.MustGet("tenant.membership").(*tenant.Membership)
}

func (a *API) scope(perm tenantperm.Key, authorizerPath bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		if err := a.authorize(c, perm, authorizerPath); err != nil {
			fail(c, err)
			c.Abort()
			return
		}
		c.Next()
	}
}

var errTenantDisabled = errors.New("租户已停用")

func (a *API) authorize(c *gin.Context, perm tenantperm.Key, authorizerPath bool) error {
	id, ok := positiveID(c.Param("tid"))
	if !ok {
		return tenant.ErrNotFound
	}
	return a.authorizeTenant(c, id, currentUser(c).ID, perm, authorizerPath)
}

func (a *API) authorizeTenant(c *gin.Context, id, uid int64, perm tenantperm.Key, authorizerPath bool) error {
	if authorizerPath {
		return a.authorizeTenantApp(c, id, uid, perm, c.Param("appid"))
	}
	return a.authorizeTenantApp(c, id, uid, perm, "")
}

func (a *API) authorizeTenantApp(c *gin.Context, id, uid int64, perm tenantperm.Key, appID string) error {
	ctx, store := c.Request.Context(), a.deps.Management
	tn, err := store.Get(ctx, id)
	if err != nil {
		return err
	}
	member, err := store.GetMember(ctx, id, uid)
	if err != nil {
		return err
	}
	oplog.SetTarget(c, oplog.Target{TenantID: &id})
	if tn.Status != tenant.StatusActive {
		return errTenantDisabled
	}
	c.Set("tenant.membership", &tenant.Membership{Tenant: *tn, Role: member.Role})
	if appID != "" {
		if err := a.checkOwnership(ctx, appID, id); err != nil {
			return err
		}
		oplog.SetTarget(c, oplog.Target{TenantID: &id, AppID: appID})
		if member.Role == tenantperm.RoleUser {
			assigned, err := store.HasMemberAuthorizer(ctx, id, uid, appID)
			if err != nil {
				return err
			}
			if !assigned {
				return tenant.ErrNotFound
			}
		}
	}
	if member.Role == tenantperm.RoleOwner || perm == PermMember || perm == PermCustom {
		return nil
	}
	if perm == PermOwner {
		return tenant.ErrForbidden
	}
	granted, err := store.HasPermission(ctx, id, member.Role, perm)
	if err != nil {
		return err
	}
	if !granted {
		return tenant.ErrForbidden
	}
	return nil
}

func (a *API) checkOwnership(ctx context.Context, appID string, id int64) error {
	owner, err := a.deps.Ownership.TenantOf(ctx, appID)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, authorizer.ErrNotFound) {
		return tenant.ErrNotFound
	}
	if err != nil {
		return err
	}
	if owner == nil || *owner != id {
		return tenant.ErrNotFound
	}
	return nil
}
