package userapi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminuser"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/sms"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

const (
	userKey             = "tenant_account"
	captchaPerMinute    = 30
	passwordMaxFailures = 10
)

func (a *API) challenge(c *gin.Context) {
	now := time.Now()
	key := "wxcp:captcha:ip:" + c.ClientIP() + ":" + now.UTC().Format("200601021504")
	n, err := a.deps.Cache.IncrWithTTL(c.Request.Context(), key, time.Minute)
	if err != nil {
		fail(c, err)
		return
	}
	if n > captchaPerMinute {
		httpx.ErrorS(c, httpx.SubTooManyRequests, "请求过于频繁，请稍后再试")
		return
	}
	challenge, err := a.deps.Captcha.Challenge(c.Request.Context())
	if err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, challenge)
}

func (a *API) sendCode(c *gin.Context) {
	var req struct {
		Phone        string `json:"phone" binding:"required"`
		Scene        string `json:"scene" binding:"required"`
		CaptchaID    string `json:"captcha_id"`
		CaptchaValue string `json:"captcha_value" binding:"required"`
	}
	if !bind(c, &req) || !validPhone(c, req.Phone) {
		return
	}
	if !sms.ValidScene(req.Scene) {
		httpx.ErrorL(c, http.StatusBadRequest, "scene 须为 login、register 或 reset_password")
		return
	}
	ctx, ip := c.Request.Context(), c.ClientIP()
	if err := a.deps.Captcha.Verify(ctx, req.CaptchaID, req.CaptchaValue, ip); err != nil {
		fail(c, err)
		return
	}
	scene := req.Scene
	if scene != sms.SceneRegister {
		row, err := a.accountForSMS(ctx, req.Phone)
		if scene == sms.SceneResetPassword {
			if err != nil {
				a.deps.Logger.ErrorContext(ctx, "查询重置短信账号失败", "request_id", httpx.RequestID(c), "err", err)
			} else if row != nil && row.Status == account.StatusActive {
				a.sendResetCode(ctx, req.Phone, accountCredentialScope(scene, row), ip, httpx.RequestID(c))
			}
			httpx.NoData(c)
			return
		}
		if err != nil {
			fail(c, err)
			return
		}
		scene = accountCredentialScope(scene, row)
	}
	if err := a.deps.SMS.Send(ctx, req.Phone, scene, ip); err != nil {
		fail(c, err)
		return
	}
	httpx.NoData(c)
}

func (a *API) sendResetCode(ctx context.Context, phone, scene, ip, requestID string) {
	// 将短信供应商的延时和结果与响应分离，避免暴露手机号是否注册。
	select {
	case a.resetSlots <- struct{}{}:
	default:
		a.deps.Logger.WarnContext(ctx, "重置短信发送并发已满", "request_id", requestID)
		return
	}
	go func() {
		defer func() { <-a.resetSlots }()
		sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
		defer cancel()
		err := a.deps.SMS.Send(sendCtx, phone, scene, ip)
		if err != nil && !errors.Is(err, sms.ErrTooFrequent) && !errors.Is(err, sms.ErrDailyQuota) {
			a.deps.Logger.WarnContext(sendCtx, "发送重置短信失败", "request_id", requestID, "err", err)
		}
	}()
}

func (a *API) accountForSMS(ctx context.Context, phone string) (*account.Account, error) {
	row, err := a.deps.Accounts.GetByPhone(ctx, phone)
	if errors.Is(err, account.ErrNotFound) {
		return nil, nil
	}
	return row, err
}

func accountCredentialScope(key string, row *account.Account) string {
	if row == nil {
		return key
	}
	return fmt.Sprintf("%s:%d:%d", key, row.ID, row.SessionVersion)
}

func (a *API) registerAccount(c *gin.Context) {
	var req struct {
		Phone    string `json:"phone" binding:"required"`
		Code     string `json:"code" binding:"required"`
		Nickname string `json:"nickname"`
		Password string `json:"password" binding:"required"`
	}
	if !bind(c, &req) || !validPhone(c, req.Phone) {
		return
	}
	nickname := strings.TrimSpace(req.Nickname)
	if !validNickname(c, nickname) {
		return
	}
	if err := passwordLengthError(req.Password); err != nil {
		fail(c, err)
		return
	}
	ctx := c.Request.Context()
	if err := a.deps.SMS.Verify(ctx, req.Phone, sms.SceneRegister, req.Code); err != nil {
		fail(c, err)
		return
	}
	hash, err := adminuser.HashPassword(req.Password)
	if err != nil {
		fail(c, err)
		return
	}
	row, err := a.deps.Accounts.Create(ctx, req.Phone, hash, nickname)
	switch {
	case errors.Is(err, account.ErrPhoneExists):
		httpx.ErrorS(c, httpx.SubPhoneAlreadyRegistered, "该手机号已有账号，请登录")
		return
	case err != nil:
		fail(c, err)
		return
	}
	oplog.SetActor(c, tenantActor(row))
	a.login(c, row, sms.ErrInvalidCode)
}

func (a *API) loginSMS(c *gin.Context) {
	var req struct {
		Phone string `json:"phone" binding:"required"`
		Code  string `json:"code" binding:"required"`
	}
	if !bind(c, &req) || !validPhone(c, req.Phone) {
		return
	}
	ctx := c.Request.Context()
	row, err := a.accountForSMS(ctx, req.Phone)
	if err != nil {
		fail(c, err)
		return
	}
	if err := a.deps.SMS.Verify(ctx, req.Phone, accountCredentialScope(sms.SceneLogin, row), req.Code); err != nil {
		fail(c, err)
		return
	}
	if row == nil {
		row, err = a.deps.Accounts.Create(ctx, req.Phone, "", "")
		if errors.Is(err, account.ErrPhoneExists) {
			err = sms.ErrInvalidCode
		}
		if err != nil {
			fail(c, err)
			return
		}
	}
	a.login(c, row, sms.ErrInvalidCode)
}

func (a *API) loginPassword(c *gin.Context) {
	var req struct {
		Phone    string `json:"phone" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if !bind(c, &req) || !validPhone(c, req.Phone) {
		return
	}

	row, err := a.checkPassword(c.Request.Context(), req.Phone, req.Password)
	if err != nil {
		fail(c, err)
		return
	}
	a.login(c, row, adminuser.ErrBadCredentials)
}

func (a *API) checkPassword(ctx context.Context, phone, password string) (*account.Account, error) {
	lockKey, token := "wxcp:pwdcheck:"+phone, rand.Text()
	locked, err := a.deps.Cache.SetNX(ctx, lockKey, token, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, errLoginBusy
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := a.deps.Cache.ReleaseLock(releaseCtx, lockKey, token); err != nil {
			a.deps.Logger.WarnContext(releaseCtx, "释放密码验证锁失败", "err", err)
		}
	}()

	row, err := a.accountForSMS(ctx, phone)
	if err != nil {
		return nil, err
	}
	key := accountCredentialScope("wxcp:pwdfail:"+phone, row)
	raw, found, err := a.deps.Cache.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	if found {
		n, parseErr := strconv.Atoi(raw)
		if parseErr != nil {
			return nil, fmt.Errorf("读取密码错误次数: %w", parseErr)
		}
		if n >= passwordMaxFailures {
			return nil, errLocked
		}
	}

	if row != nil && row.HasPassword() && len(password) <= adminuser.MaxPasswordLen &&
		adminuser.VerifyPassword(row.PasswordHash, password) == nil {
		if row.Status != account.StatusActive {
			return nil, errDisabled
		}
		if err := a.deps.Cache.Del(ctx, key); err != nil {
			return nil, err
		}
		return row, nil
	}

	n, err := a.deps.Cache.IncrWithTTL(ctx, key, time.Hour)
	if err != nil {
		return nil, err
	}
	if n >= passwordMaxFailures {
		return nil, errLocked
	}
	return nil, adminuser.ErrBadCredentials
}

func (a *API) login(c *gin.Context, row *account.Account, staleCredential error) {
	if row.Status != account.StatusActive {
		fail(c, errDisabled)
		return
	}
	ctx := c.Request.Context()
	id, err := a.deps.Sessions.Create(ctx, row.ID, row.SessionVersion, row.PasswordHash)
	if err != nil {
		fail(c, err)
		return
	}

	// 如果凭据在验证与会话签发间变化，重读阻止旧凭据获得会话。
	current, err := a.deps.Accounts.GetByID(ctx, row.ID)
	if err == nil {
		switch {
		case current.Phone != row.Phone || current.PasswordHash != row.PasswordHash || current.SessionVersion != row.SessionVersion:
			err = staleCredential
		case current.Status != account.StatusActive:
			err = errDisabled
		}
	} else if errors.Is(err, account.ErrNotFound) {
		err = staleCredential
	}
	if err != nil {
		if cleanupErr := a.deps.Sessions.Destroy(ctx, id); cleanupErr != nil {
			a.deps.Logger.Warn("清理未下发的租户会话失败", "request_id", httpx.RequestID(c), "err", cleanupErr)
		}
		fail(c, err)
		return
	}
	if err := a.deps.Accounts.TouchLogin(ctx, row.ID, c.ClientIP()); err != nil {
		a.deps.Logger.Warn("记录租户账号登录失败", "request_id", httpx.RequestID(c), "err", err)
	}
	a.deps.Sessions.SetCookie(c, id)
	httpx.OK(c, accountResponse(current))
}

func passwordLengthError(password string) error {
	switch {
	case len(password) < adminuser.MinPasswordLen:
		return adminuser.ErrPasswordTooShort
	case len(password) > adminuser.MaxPasswordLen:
		return adminuser.ErrPasswordTooLong
	default:
		return nil
	}
}

func (a *API) resetPassword(c *gin.Context) {
	var req struct {
		Phone       string `json:"phone" binding:"required"`
		Code        string `json:"code" binding:"required"`
		NewPassword string `json:"new_password" binding:"required"`
	}
	if !bind(c, &req) || !validPhone(c, req.Phone) {
		return
	}
	if err := passwordLengthError(req.NewPassword); err != nil {
		fail(c, err)
		return
	}
	ctx := c.Request.Context()
	row, err := a.accountForSMS(ctx, req.Phone)
	switch {
	case err != nil:
		fail(c, err)
		return
	case row == nil:
		fail(c, sms.ErrInvalidCode)
		return
	}
	if err := a.deps.SMS.Verify(ctx, req.Phone, accountCredentialScope(sms.SceneResetPassword, row), req.Code); err != nil {
		fail(c, err)
		return
	}
	oplog.SetActor(c, tenantActor(row))
	if row.Status != account.StatusActive {
		fail(c, errDisabled)
		return
	}
	hash, err := adminuser.HashPassword(req.NewPassword)
	if err == nil {
		err = a.deps.Accounts.UpdatePassword(ctx, row, hash)
	}
	if errors.Is(err, account.ErrCredentialChanged) {
		err = sms.ErrInvalidCode
	}
	if err != nil {
		fail(c, err)
		return
	}
	a.revokeSessions(c, row)
	httpx.NoData(c)
}

// 凭据更新已推进数据库版本，清理 Redis 失败也不影响旧会话失效。
func (a *API) revokeSessions(c *gin.Context, row *account.Account) {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 3*time.Second)
	defer cancel()
	if err := a.deps.Sessions.DestroyVersion(cleanupCtx, row.ID, row.SessionVersion); err != nil {
		a.deps.Logger.WarnContext(cleanupCtx, "清理已失效的租户会话失败", "request_id", httpx.RequestID(c), "err", err)
	}
}

func (a *API) requireUser(c *gin.Context) {
	id, _ := c.Cookie(usersession.CookieName)
	row, err := a.resolveUser(c.Request.Context(), id)
	if err != nil {
		fail(c, err)
		c.Abort()
		return
	}
	c.Set(userKey, row)
	c.Next()
}

func (a *API) resolveUser(ctx context.Context, id string) (*account.Account, error) {
	aid, version, err := a.deps.Sessions.Resolve(ctx, id)
	if err != nil {
		return nil, err
	}
	row, err := a.deps.Accounts.GetByID(ctx, aid)
	if errors.Is(err, account.ErrNotFound) || err == nil &&
		(row.Status != account.StatusActive || row.SessionVersion != version || !usersession.MatchesCredential(id, row.PasswordHash)) {
		if err := a.deps.Sessions.Destroy(ctx, id); err != nil {
			a.deps.Logger.WarnContext(ctx, "清理已失效的租户会话失败")
		}
		return nil, usersession.ErrNoSession
	}
	return row, err
}

func (a *API) renewCookie(c *gin.Context) {
	id, _ := c.Cookie(usersession.CookieName)
	a.deps.Sessions.SetCookie(c, id)
	c.Next()
}

func (a *API) logout(c *gin.Context) {
	id, _ := c.Cookie(usersession.CookieName)
	if err := a.deps.Sessions.Destroy(c.Request.Context(), id); err != nil {
		fail(c, err)
		return
	}
	a.deps.Sessions.ClearCookie(c)
	httpx.NoData(c)
}

func (a *API) me(c *gin.Context) {
	httpx.OK(c, accountResponse(currentUser(c)))
}

func (a *API) updateNickname(c *gin.Context) {
	var req struct {
		Nickname *string `json:"nickname"`
	}
	if c.ShouldBindJSON(&req) != nil || req.Nickname == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请填写昵称")
		return
	}
	nickname := strings.TrimSpace(*req.Nickname)
	if !validNickname(c, nickname) {
		return
	}
	if err := a.deps.Accounts.UpdateNickname(c.Request.Context(), currentUser(c).ID, nickname); err != nil {
		fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"nickname": nickname})
}

// PublicOrigin 使用配置的首个官网来源作为工作台的文档入口。
func (a *API) PublicOrigin() string {
	if len(a.deps.PublicOrigins) == 0 {
		return ""
	}
	return a.deps.PublicOrigins[0]
}

func (a *API) requirePublicOrigin(c *gin.Context) {
	c.Writer.Header().Add("Vary", "Origin")
	origin := c.GetHeader("Origin")
	if origin == "" || !slices.Contains(a.deps.PublicOrigins, origin) {
		httpx.ErrorL(c, http.StatusForbidden, "不允许此来源查询登录状态")
		c.Abort()
		return
	}
	c.Header("Access-Control-Allow-Origin", origin)
	c.Header("Access-Control-Allow-Credentials", "true")
	c.Next()
}

func (a *API) siteSession(c *gin.Context) {
	user := currentUser(c)
	data := gin.H{"phone_masked": account.MaskPhone(user.Phone)}
	if user.Nickname != "" {
		data["nickname"] = user.Nickname
	}
	httpx.OK(c, data)
}

func currentUser(c *gin.Context) *account.Account {
	return c.MustGet(userKey).(*account.Account)
}

type accountItem struct {
	ID          string `json:"account_id"`
	Phone       string `json:"phone"`
	HasPassword bool   `json:"has_password"`
	Nickname    string `json:"nickname,omitempty"`
}

func accountResponse(row *account.Account) accountItem {
	return accountItem{ID: strconv.FormatInt(row.ID, 10), Phone: row.Phone, HasPassword: row.HasPassword(), Nickname: row.Nickname}
}

func validPhone(c *gin.Context, phone string) bool {
	if account.ValidPhone(phone) {
		return true
	}
	httpx.ErrorL(c, http.StatusBadRequest, "phone 须为中国大陆 11 位手机号")
	return false
}

func validNickname(c *gin.Context, nickname string) bool {
	if utf8.RuneCountInString(nickname) <= 40 {
		return true
	}
	httpx.ErrorL(c, http.StatusBadRequest, "昵称最多 40 个字符")
	return false
}
