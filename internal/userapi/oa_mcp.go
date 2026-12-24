package userapi

import (
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/projectmcp"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"github.com/gin-gonic/gin"
)

func (a *API) oaMCPAccess(c *gin.Context) {
	var in struct {
		oaScope
		UserID  int64  `json:"user_id,string"`
		TokenID int64  `json:"token_id,string"`
		Version int    `json:"version"`
		Tool    string `json:"tool"`
	}
	if !a.readOARequest(c, &in) {
		return
	}
	tid, ok := positiveID(in.TenantID)
	if !ok || in.Binding == "" || a.deps.Projects == nil {
		fail(c, tenant.ErrForbidden)
		return
	}
	err := projectmcp.CheckOA(c.Request.Context(), a.deps.Projects, in.TokenID, in.Version, project.Actor{TenantID: tid, UserID: in.UserID}, in.AppID, in.Binding, in.Tool)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{})
}
func (a *API) oaMCPConfirm(c *gin.Context) {
	var in struct {
		oaSessionRequest
		Ticket   string `json:"ticket"`
		DraftID  string `json:"draft_id"`
		Revision string `json:"revision"`
	}
	if !a.readOARequest(c, &in) {
		return
	}
	binding, err := a.resolveOAOperator(c, in.oaSessionRequest)
	if err != nil {
		fail(c, err)
		return
	}
	if a.deps.Projects == nil || in.Ticket == "" {
		fail(c, tenant.ErrForbidden)
		return
	}
	err = projectmcp.ConfirmPush(c.Request.Context(), a.deps.Projects, a.deps.Cache, project.Actor{TenantID: tenantID(c), UserID: currentUser(c).ID}, in.AppID, binding, in.Ticket, in.DraftID, in.Revision)
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{})
}
