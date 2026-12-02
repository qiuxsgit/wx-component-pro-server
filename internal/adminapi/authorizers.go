package adminapi

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
)

// appIDPattern 与 /inner 保持同一套校验：appid 会拼进缓存键与锁键。
var appIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

func (a *API) registerAuthorizers(g *gin.RouterGroup) {
	g.GET("/authorizers", a.listAuthorizers)
	g.GET("/authorizers/:appid", a.getAuthorizer)
	g.GET("/authorizers/:appid/funcinfo", a.getAuthorizerFuncInfo)
}

// authorizerSummary 是左栏列表要的字段。
//
// [重要] 逐字段显式构造，不序列化 *authorizer.Profile。将来给 Profile 加
// token 类字段时，这里不会自动多出新字段 —— 必须有人显式加一行才会泄露。
func authorizerSummary(p *authorizer.Profile) gin.H {
	return gin.H{
		"appid":        p.AppID,
		"account_type": p.AccountType,
		"nick_name":    p.NickName,
		"head_img":     p.HeadImg,
		"auth_status":  p.AuthStatus,
	}
}

// authorizerDetail 是账号详情页要的字段。同样逐字段显式构造。
//
// 注意这里刻意没有 raw_info：那是微信 api_get_authorizer_info 的原文快照，
// 里头带 authorizer_access_token / authorizer_refresh_token。
func authorizerDetail(p *authorizer.Profile) gin.H {
	return gin.H{
		"appid":           p.AppID,
		"account_type":    p.AccountType,
		"nick_name":       p.NickName,
		"head_img":        p.HeadImg,
		"user_name":       p.UserName,
		"alias":           p.Alias,
		"principal_name":  p.PrincipalName,
		"service_type":    p.ServiceType,
		"verify_type":     p.VerifyType,
		"auth_status":     p.AuthStatus,
		"authorized_at":   p.AuthorizedAt,
		"unauthorized_at": p.UnauthorizedAt,
		"created_at":      p.CreatedAt,
		"updated_at":      p.UpdatedAt,
	}
}

func (a *API) listAuthorizers(c *gin.Context) {
	profiles, err := a.d.Registry.AuthorizerRepo().ListProfiles(c.Request.Context())
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "获取授权方列表失败", err)
		return
	}

	// 显式初始化为空切片：nil 会序列化成 null，前端得多写一处判空。
	items := make([]gin.H, 0, len(profiles))
	for _, p := range profiles {
		items = append(items, authorizerSummary(p))
	}
	httpx.OK(c, gin.H{"items": items})
}

// appIDParam 取出并校验路径参数；不合法时已写好响应，返回 false。
func appIDParam(c *gin.Context) (string, bool) {
	appID := c.Param("appid")
	if !appIDPattern.MatchString(appID) {
		httpx.ErrorL(c, http.StatusBadRequest, "appid 格式不合法")
		return "", false
	}
	return appID, true
}

func (a *API) getAuthorizer(c *gin.Context) {
	appID, ok := appIDParam(c)
	if !ok {
		return
	}

	p, err := a.d.Registry.AuthorizerRepo().GetProfile(c.Request.Context(), appID)
	if err != nil {
		if errors.Is(err, authorizer.ErrNotFound) {
			httpx.ErrorL(c, http.StatusNotFound, "授权方不存在")
			return
		}
		httpx.Fail(c, http.StatusInternalServerError, "获取授权方信息失败", err)
		return
	}
	httpx.OK(c, authorizerDetail(p))
}

func (a *API) getAuthorizerFuncInfo(c *gin.Context) {
	appID, ok := appIDParam(c)
	if !ok {
		return
	}

	p, err := a.d.Registry.AuthorizerRepo().GetProfile(c.Request.Context(), appID)
	if err != nil {
		if errors.Is(err, authorizer.ErrNotFound) {
			httpx.ErrorL(c, http.StatusNotFound, "授权方不存在")
			return
		}
		httpx.Fail(c, http.StatusInternalServerError, "获取权限集失败", err)
		return
	}

	funcIDs := p.FuncIDs
	if funcIDs == nil {
		funcIDs = []int{}
	}
	httpx.OK(c, gin.H{"appid": p.AppID, "func_ids": funcIDs})
}
