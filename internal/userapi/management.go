package userapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *API) registerTenantRoutes(g *gin.RouterGroup) {
	reg := func(method, path string, perm tenantperm.Key, action string, h gin.HandlerFunc) {
		a.reg(g, method, path, perm, action, h)
	}
	const t = "/tenants/:tid"
	reg("GET", "/auth/me", PermMember, "", a.me)
	reg("GET", "/tenants", PermMember, "", a.listTenants)
	reg("POST", "/tenants", PermMember, oplog.ActionTenantCreate, a.createTenant)
	reg("GET", "/invitations", PermMember, "", a.invitations)
	reg("POST", "/invitations/:id/accept", PermMember, oplog.ActionInvitationAccept, a.respondInvitation(true))
	reg("POST", "/invitations/:id/decline", PermMember, oplog.ActionInvitationDecline, a.respondInvitation(false))
	reg("GET", t, PermMember, "", a.tenantDetail)
	reg("PATCH", t, tenantperm.TenantUpdate, "", a.rename)
	reg("DELETE", t, PermOwner, oplog.ActionTenantDelete, a.deleteTenant)
	reg("POST", t+"/transfer", PermOwner, oplog.ActionTenantTransfer, a.transfer)
	reg("POST", t+"/leave", PermMember, oplog.ActionTenantLeave, a.leave)
	reg("GET", t+"/members", PermMember, "", a.members)
	reg("PATCH", t+"/members/:account_id", PermOwner, oplog.ActionMemberRoleUpdate, a.setMemberRole)
	// 移除成员、邀请、撤回均先查 member.manage，避免无权限者探测目标。仓储持锁后再按目标角色判定是否必须是 owner。
	reg("DELETE", t+"/members/:account_id", tenantperm.MemberManage, "", a.removeMember)
	reg("GET", t+"/invitations", tenantperm.MemberManage, "", a.invitations)
	reg("POST", t+"/invitations", tenantperm.MemberManage, "", a.invite)
	reg("DELETE", t+"/invitations/:id", tenantperm.MemberManage, "", a.revokeInvitation)
	reg("GET", t+"/members/:account_id/authorizers", tenantperm.MemberAssign, "", a.memberAuthorizers)
	reg("PUT", t+"/members/:account_id/authorizers", tenantperm.MemberAssign, "", a.setAuthorizers)
	reg("GET", t+"/permission-catalog", PermMember, "", permissionCatalog)
	reg("GET", t+"/roles/:role/permissions", PermMember, "", a.rolePermissions)
	reg("PUT", t+"/roles/:role/permissions", PermOwner, oplog.ActionRolePermissionsUpdate, a.setPermissions)
	reg("GET", t+"/oplog", tenantperm.OplogView, "", a.operationLog)
}

func tenantID(c *gin.Context) int64 { return currentMembership(c).Tenant.ID }

func parseID(c *gin.Context, s string) (int64, bool) {
	id, ok := positiveID(s)
	if !ok {
		httpx.ErrorL(c, http.StatusBadRequest, "ID 须为正整数")
	}
	return id, ok
}

func configRole(c *gin.Context, s string) (tenantperm.Role, bool) {
	r, ok := tenantperm.ParseRole(s)
	if !ok || !r.Configurable() {
		fail(c, tenantperm.ErrRoleNotConfigurable)
		return 0, false
	}
	return r, true
}

func finish(c *gin.Context, err error) {
	if err != nil {
		fail(c, err)
		return
	}
	httpx.NoData(c)
}

func (a *API) permissions(c *gin.Context, role tenantperm.Role) ([]tenantperm.Key, error) {
	if role == tenantperm.RoleOwner {
		out := []tenantperm.Key{}
		for _, p := range tenantperm.Catalog() {
			out = append(out, p.Key)
		}
		return out, nil
	}
	keys, err := a.deps.Management.RolePermissions(c.Request.Context(), tenantID(c), role)
	if keys == nil {
		keys = []tenantperm.Key{}
	}
	return keys, err
}

func (a *API) tenantDetail(c *gin.Context) {
	m := currentMembership(c)
	keys, err := a.permissions(c, m.Role)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, struct {
		tenantItem
		OwnerAccountID int64            `json:"owner_account_id,string"`
		Permissions    []tenantperm.Key `json:"permissions"`
	}{tenantResponse(m.Tenant, m.Role), m.Tenant.OwnerAccountID, keys})
}

func (a *API) rename(c *gin.Context) {
	var body struct {
		Name string `json:"name"`
	}
	if !bind(c, &body) {
		return
	}
	finish(c, a.deps.Management.UpdateName(c.Request.Context(), tenantID(c), body.Name))
}

func (a *API) deleteTenant(c *gin.Context) {
	finish(c, a.deps.Management.Delete(c.Request.Context(), tenantID(c), currentUser(c).ID))
}

func (a *API) leave(c *gin.Context) {
	finish(c, a.deps.Management.Leave(c.Request.Context(), tenantID(c), currentUser(c).ID))
}

func (a *API) transfer(c *gin.Context) {
	var body struct {
		AccountID string `json:"account_id"`
	}
	if !bind(c, &body) {
		return
	}
	id, ok := parseID(c, body.AccountID)
	if !ok {
		return
	}
	oplog.SetDetail(c, map[string]any{"account_id": body.AccountID})
	finish(c, a.deps.Management.TransferOwner(c.Request.Context(), tenantID(c), currentUser(c).ID, id))
}

type memberItem struct {
	AccountID int64     `json:"account_id,string"`
	Phone     string    `json:"phone"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

func (a *API) members(c *gin.Context) {
	members, err := a.deps.Management.ListMembers(c.Request.Context(), tenantID(c))
	if err != nil {
		fail(c, err)
		return
	}
	out := make([]memberItem, 0, len(members))
	for _, m := range members {
		out = append(out, memberItem{m.AccountID, account.MaskPhone(m.Phone), m.Role.String(), m.CreatedAt})
	}
	httpx.OK(c, out)
}

func (a *API) setMemberRole(c *gin.Context) {
	id, ok := parseID(c, c.Param("account_id"))
	if !ok {
		return
	}
	var body struct {
		Role string `json:"role"`
	}
	if !bind(c, &body) {
		return
	}
	role, ok := configRole(c, body.Role)
	if !ok {
		return
	}
	oplog.SetDetail(c, map[string]any{"account_id": c.Param("account_id"), "role": body.Role})
	finish(c, a.deps.Management.SetMemberRole(c.Request.Context(), tenantID(c), currentUser(c).ID, id, role))
}

func (a *API) removeMember(c *gin.Context) {
	id, ok := parseID(c, c.Param("account_id"))
	if !ok {
		return
	}
	oplog.SetDetail(c, map[string]any{"account_id": c.Param("account_id")})
	finish(c, a.deps.Management.RemoveMember(c.Request.Context(), tenantID(c), currentUser(c).ID, id))
}

func (a *API) memberAuthorizers(c *gin.Context) {
	id, ok := parseID(c, c.Param("account_id"))
	if !ok {
		return
	}
	apps, err := a.deps.Management.ListMemberAuthorizers(c.Request.Context(), tenantID(c), id)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"appids": apps})
}

func (a *API) setAuthorizers(c *gin.Context) {
	id, ok := parseID(c, c.Param("account_id"))
	if !ok {
		return
	}
	var body struct {
		AppIDs []string `json:"appids" binding:"required"`
	}
	if !bind(c, &body) {
		return
	}
	oplog.SetDetail(c, map[string]any{"account_id": c.Param("account_id"), "count": len(body.AppIDs)})
	finish(c, a.deps.Management.ReplaceMemberAuthorizers(c.Request.Context(), tenantID(c), id, body.AppIDs))
}

func permissionCatalog(c *gin.Context) {
	out := []gin.H{}
	for _, p := range tenantperm.Catalog() {
		out = append(out, gin.H{"key": p.Key, "name": p.Name, "ceiling": p.Ceiling.String()})
	}
	httpx.OK(c, out)
}

func (a *API) rolePermissions(c *gin.Context) {
	role, ok := configRole(c, c.Param("role"))
	if !ok {
		return
	}
	keys, err := a.permissions(c, role)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"permissions": keys})
}

func (a *API) setPermissions(c *gin.Context) {
	role, ok := configRole(c, c.Param("role"))
	if !ok {
		return
	}
	var body struct {
		Keys []tenantperm.Key `json:"permissions" binding:"required"`
	}
	if !bind(c, &body) {
		return
	}
	keys, err := tenantperm.Normalize(role, body.Keys)
	if err != nil {
		fail(c, err)
		return
	}
	oplog.SetDetail(c, map[string]any{"role": role.String(), "permissions": keys})
	finish(c, a.deps.Management.ReplaceRolePermissionsAsOwner(c.Request.Context(), tenantID(c), currentUser(c).ID, role, keys))
}

type invitationItem struct {
	ID         int64                   `json:"id,string"`
	TenantID   int64                   `json:"tenant_id,string"`
	TenantName string                  `json:"tenant_name"`
	Phone      string                  `json:"phone"`
	Role       string                  `json:"role"`
	InviterID  int64                   `json:"inviter_account_id,string"`
	Status     tenant.InvitationStatus `json:"status"`
	ExpiresAt  time.Time               `json:"expires_at"`
	CreatedAt  time.Time               `json:"created_at"`
}

func invitationResponse(i tenant.Invitation) invitationItem {
	return invitationItem{i.ID, i.TenantID, i.TenantName, account.MaskPhone(i.Phone), i.Role.String(), i.InviterAccountID, i.Status, i.ExpiresAt, i.CreatedAt}
}

func (a *API) invitations(c *gin.Context) {
	var items []tenant.Invitation
	var err error
	if c.Param("tid") == "" {
		items, err = a.deps.Management.ListPendingInvitations(c.Request.Context(), currentUser(c).Phone)
	} else {
		items, err = a.deps.Management.ListInvitations(c.Request.Context(), tenantID(c))
	}
	if err != nil {
		fail(c, err)
		return
	}
	out := make([]invitationItem, 0, len(items))
	for _, i := range items {
		out = append(out, invitationResponse(i))
	}
	httpx.OK(c, out)
}

func (a *API) respondInvitation(accept bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c, c.Param("id"))
		if !ok {
			return
		}
		u := currentUser(c)
		i, err := a.deps.Management.RespondInvitation(c.Request.Context(), id, u.ID, u.Phone, accept)
		if i != nil {
			oplog.SetTarget(c, oplog.Target{TenantID: &i.TenantID})
			oplog.SetDetail(c, map[string]any{"invitation_id": strconv.FormatInt(i.ID, 10)})
		}
		finish(c, err)
	}
}

func (a *API) invite(c *gin.Context) {
	var body struct {
		Phone string `json:"phone"`
		Role  string `json:"role"`
	}
	if !bind(c, &body) || !validPhone(c, body.Phone) {
		return
	}
	role, ok := configRole(c, body.Role)
	if !ok {
		return
	}
	oplog.SetDetail(c, map[string]any{"phone": account.MaskPhone(body.Phone), "role": body.Role})
	inv, err := a.deps.Management.Invite(c.Request.Context(), tenantID(c), currentUser(c).ID, body.Phone, role)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.Created(c, invitationResponse(*inv))
}

func (a *API) revokeInvitation(c *gin.Context) {
	id, ok := parseID(c, c.Param("id"))
	if !ok {
		return
	}
	oplog.SetDetail(c, map[string]any{"invitation_id": c.Param("id")})
	finish(c, a.deps.Management.RevokeInvitation(c.Request.Context(), tenantID(c), currentUser(c).ID, id))
}
