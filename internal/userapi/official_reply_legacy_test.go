package userapi

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/officialreply"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

func (a *legacyAPI) registerOfficialReply(g *gin.RouterGroup) {
	repo := a.OfficialReply
	if repo == nil {
		return
	}
	const path = "/tenants/:tid/authorizers/:appid/auto-reply"
	a.reg(g, "GET", path, PermMember, "", func(c *gin.Context) {
		cfg, err := repo.Get(c.Request.Context(), tenantID(c), c.Param("appid"))
		if err != nil {
			fail(c, err)
			return
		}
		httpx.OK(c, cfg)
	})
	a.reg(g, "PUT", path, tenantperm.OfficialReplyManage, "", func(c *gin.Context) {
		var cfg officialreply.Config
		if c.GetHeader("X-Workspace-Request") != "1" || c.ShouldBindJSON(&cfg) != nil {
			httpx.ErrorL(c, 400, "请在工作台内提交完整的规则")
			return
		}
		if err := cfg.Validate(); err != nil {
			httpx.ErrorL(c, 400, err.Error())
			return
		}
		saved, err := repo.Save(c.Request.Context(), tenantID(c), c.Param("appid"), cfg)
		if errors.Is(err, officialreply.ErrConflict) {
			httpx.ErrorL(c, http.StatusConflict, err.Error())
			return
		}
		if err != nil {
			fail(c, err)
			return
		}
		httpx.OK(c, saved)
	})
	a.reg(g, "POST", path+"/match", PermMember, "oa.reply.match", func(c *gin.Context) {
		var in struct {
			Version int    `json:"version"`
			Kind    string `json:"kind"`
			Value   string `json:"value"`
		}
		if c.GetHeader("X-Workspace-Request") != "1" || c.ShouldBindJSON(&in) != nil || in.Kind == "" {
			httpx.ErrorL(c, 400, "请在工作台内选择测试消息")
			return
		}
		cfg, err := repo.Get(c.Request.Context(), tenantID(c), c.Param("appid"))
		if err != nil {
			fail(c, err)
			return
		}
		if in.Version != cfg.Version {
			httpx.ErrorL(c, http.StatusConflict, officialreply.ErrConflict.Error())
			return
		}
		httpx.OK(c, gin.H{"index": cfg.Match(in.Kind, in.Value)})
	})
}
