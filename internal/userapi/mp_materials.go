package userapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
)

func (a *API) registerFiling(g *gin.RouterGroup) {
	session := func(c *gin.Context) mpfiling.Scope {
		u := currentUser(c)
		return mpfiling.Scope{TenantID: tenantID(c), Actor: u.ID, SessionVersion: u.SessionVersion, UpdatedBy: account.MaskPhone(u.Phone)}
	}
	for _, r := range a.deps.Authorizers.FilingRoutes(PermMember, session) {
		a.reg(g, r.Method, r.Path, r.Permission, r.Audit, func(c *gin.Context) {
			if r.Method != http.MethodGet && c.GetHeader("X-Workspace-Request") != "1" {
				httpx.ErrorL(c, http.StatusBadRequest, "请在工作台内操作")
				return
			}
			r.Handler(c)
		})
	}
}
