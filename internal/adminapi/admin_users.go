package adminapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
)

func (a *API) registerAdminUsers(g *gin.RouterGroup) {
	g.GET("/admin-users", requireOwner, a.listAdminUsers)
	a.write(g, http.MethodPost, "/admin-users", oplog.ActionPlatformAdminCreate, requireOwner, a.createAdminUser)
	a.write(g, http.MethodPatch, "/admin-users/:id", oplog.ActionPlatformAdminUpdate, requireOwner, a.updateAdminUser)
}

func requireOwner(c *gin.Context) {
	if adminsession.Role(c) != adminuser.RoleOwner {
		httpx.ErrorS(c, httpx.SubForbidden, "没有权限管理平台管理员")
		c.Abort()
	}
}

func adminSummary(user *adminuser.User) gin.H {
	return gin.H{
		"id":            strconv.FormatInt(user.ID, 10),
		"username":      user.Username,
		"status":        user.Status,
		"role":          user.Role,
		"last_login_at": user.LastLoginAt,
		"last_login_ip": user.LastLoginIP,
		"created_at":    user.CreatedAt,
		"updated_at":    user.UpdatedAt,
	}
}

func (a *API) listAdminUsers(c *gin.Context) {
	users, err := a.d.Users.List(c.Request.Context())
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "获取管理员列表失败", err)
		return
	}
	items := make([]gin.H, 0, len(users))
	for i := range users {
		items = append(items, adminSummary(&users[i]))
	}
	httpx.OK(c, gin.H{"items": items})
}

func hashAdminPassword(c *gin.Context, password string) (string, bool) {
	hash, err := adminuser.HashPassword(password)
	if errors.Is(err, adminuser.ErrPasswordTooShort) || errors.Is(err, adminuser.ErrPasswordTooLong) {
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return "", false
	}
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "设置管理员密码失败", err)
		return "", false
	}
	return hash, true
}

func (a *API) createAdminUser(c *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.ErrorL(c, http.StatusBadRequest, "用户名或密码格式错误")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || utf8.RuneCountInString(req.Username) > 64 {
		httpx.ErrorL(c, http.StatusBadRequest, "用户名须为 1 至 64 个字符")
		return
	}
	hash, ok := hashAdminPassword(c, req.Password)
	if !ok {
		return
	}
	user, err := a.d.Users.Create(c.Request.Context(), req.Username, hash)
	if errors.Is(err, adminuser.ErrUserExists) {
		httpx.ErrorL(c, http.StatusConflict, "管理员账号已存在")
		return
	}
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "创建管理员账号失败", err)
		return
	}
	oplog.SetDetail(c, map[string]any{"admin_user_id": strconv.FormatInt(user.ID, 10)})
	httpx.Created(c, adminSummary(user))
}

func (a *API) updateAdminUser(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.ErrorL(c, http.StatusBadRequest, "管理员 ID 格式错误")
		return
	}
	var req struct {
		Status   *int    `json:"status"`
		Password *string `json:"password"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || (req.Status == nil) == (req.Password == nil) {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择修改状态或密码")
		return
	}
	detail := map[string]any{"admin_user_id": strconv.FormatInt(id, 10)}
	var hash string
	if req.Status != nil {
		if *req.Status != 0 && *req.Status != 1 {
			httpx.ErrorL(c, http.StatusBadRequest, "状态必须为 0 或 1")
			return
		}
		detail["status"] = *req.Status
	} else {
		var ok bool
		hash, ok = hashAdminPassword(c, *req.Password)
		if !ok {
			return
		}
	}
	oplog.SetDetail(c, detail)
	ctx := c.Request.Context()
	version, err := a.d.Users.Update(ctx, id, req.Status, hash)
	switch {
	case errors.Is(err, adminuser.ErrNotFound):
		httpx.ErrorS(c, httpx.SubNotFound, "管理员账号不存在")
		return
	case errors.Is(err, adminuser.ErrCannotDisable):
		httpx.ErrorS(c, httpx.SubCannotDisableAdminUser, err.Error())
		return
	case err != nil:
		httpx.Fail(c, http.StatusInternalServerError, "更新管理员账号失败", err)
		return
	}
	if version != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		if err := a.d.AdminSession.DestroyVersion(cleanup, id, *version); err != nil {
			a.d.Logger.WarnContext(cleanup, "清理旧版管理员会话失败", "admin_user_id", id, "err", err)
		}
	}
	httpx.NoData(c)
}
