package userapi

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/usersession"
)

const phoneProofTTL = 5 * time.Minute

func phoneChangeScope(c *gin.Context) string {
	user := currentUser(c)
	cookie, _ := c.Cookie(usersession.CookieName)
	return fmt.Sprintf("%d:%d:%x", user.ID, user.SessionVersion, sha256.Sum256([]byte(cookie)))
}

func (a *API) phoneProof(c *gin.Context, scope string) (string, bool) {
	proof, found, err := a.deps.Cache.Get(c.Request.Context(), "wxcp:phone-change:"+scope)
	if err != nil {
		fail(c, err)
		return "", false
	}
	if !found {
		httpx.ErrorS(c, httpx.SubPhoneVerificationExpired, "当前手机号验证已失效，请重新验证")
	}
	return proof, found
}

func (a *API) sendPhoneCode(c *gin.Context) {
	var req struct {
		NewPhone     *string `json:"new_phone"`
		CaptchaID    string  `json:"captcha_id"`
		CaptchaValue string  `json:"captcha_value" binding:"required"`
	}
	if !bind(c, &req) {
		return
	}
	phone, scope := currentUser(c).Phone, phoneChangeScope(c)
	scene := "change_phone_old:" + scope
	if req.NewPhone != nil {
		if !validNewPhone(c, *req.NewPhone) {
			return
		}
		proof, ok := a.phoneProof(c, scope)
		if !ok {
			return
		}
		phone, scene = *req.NewPhone, "change_phone_new:"+proof
	}
	ctx, ip := c.Request.Context(), c.ClientIP()
	if err := a.deps.Captcha.Verify(ctx, req.CaptchaID, req.CaptchaValue, ip); err != nil {
		fail(c, err)
		return
	}
	if err := a.deps.SMS.Send(ctx, phone, scene, ip); err != nil {
		fail(c, err)
		return
	}
	httpx.NoData(c)
}

func (a *API) verifyCurrentPhone(c *gin.Context) {
	var req struct {
		Code string `json:"code" binding:"required"`
	}
	if !bind(c, &req) {
		return
	}
	ctx, scope := c.Request.Context(), phoneChangeScope(c)
	if err := a.deps.SMS.Verify(ctx, currentUser(c).Phone, "change_phone_old:"+scope, req.Code); err != nil {
		fail(c, err)
		return
	}
	if err := a.deps.Cache.Set(ctx, "wxcp:phone-change:"+scope, rand.Text(), phoneProofTTL); err != nil {
		fail(c, err)
		return
	}
	httpx.NoData(c)
}

func (a *API) changePhone(c *gin.Context) {
	var req struct {
		NewPhone string `json:"new_phone" binding:"required"`
		Code     string `json:"code" binding:"required"`
	}
	if !bind(c, &req) || !validNewPhone(c, req.NewPhone) {
		return
	}
	proof, ok := a.phoneProof(c, phoneChangeScope(c))
	if !ok {
		return
	}
	ctx, current := c.Request.Context(), currentUser(c)
	if err := a.deps.SMS.Verify(ctx, req.NewPhone, "change_phone_new:"+proof, req.Code); err != nil {
		fail(c, err)
		return
	}
	switch err := a.deps.Accounts.UpdatePhone(ctx, current, req.NewPhone); {
	case errors.Is(err, account.ErrPhoneExists):
		httpx.ErrorS(c, httpx.SubPhoneAlreadyRegistered, "该手机号已被其他账号使用")
	case errors.Is(err, account.ErrCredentialChanged):
		fail(c, usersession.ErrNoSession)
	case err != nil:
		fail(c, err)
	default:
		oplog.SetDetail(c, map[string]any{"new_phone": account.MaskPhone(req.NewPhone)})
		a.deps.Sessions.ClearCookie(c)
		a.revokeSessions(c, current)
		httpx.NoData(c)
	}
}

func validNewPhone(c *gin.Context, phone string) bool {
	if !validPhone(c, phone) {
		return false
	}
	if currentUser(c).Phone == phone {
		httpx.ErrorL(c, http.StatusBadRequest, "请输入与当前手机号不同的号码")
		return false
	}
	return true
}
