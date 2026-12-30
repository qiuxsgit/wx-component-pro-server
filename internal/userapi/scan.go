package userapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authflow"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"github.com/gin-gonic/gin"
)

const scanPath = "/tenants/:tid/authorizers/scan-attempts"
const callbackPath = "/auth/wechat/scan/callback"
const attemptPrefix = "wxcp:scan:attempt:"
const statePrefix = "wxcp:scan:state:"

type scanResult struct {
	Status  string `json:"status"`
	AppID   string `json:"appid,omitempty"`
	Message string `json:"message,omitempty"`
}
type scanAttempt struct {
	ExpectedAppID  string `json:",omitempty"`
	SessionVersion int64  `json:",omitempty"`
	Processing     bool
	Actor, Tenant  int64
	Expires        time.Time
	Result         scanResult
}

func (a *API) registerScan(g, protected *gin.RouterGroup) {
	a.reg(protected, "POST", scanPath, tenantperm.AuthorizerAuthorize, "", a.startScan)
	a.reg(protected, "GET", scanPath+"/:attempt_id", tenantperm.AuthorizerAuthorize, "", a.pollScan)
	a.reg(g, "GET", callbackPath, PermCustom, "", a.scanCallback)
}

func (a *API) startScan(c *gin.Context) {
	var body struct {
		AuthType       int     `json:"auth_type"`
		RegistrationID *string `json:"registration_id"`
	}
	if !bind(c, &body) {
		return
	}
	if body.AuthType < 1 || body.AuthType > 3 {
		httpx.ErrorL(c, 400, "auth_type 须为 1/2/3")
		return
	}
	var expected string
	if body.RegistrationID != nil {
		var ok bool
		expected, ok = a.registrationTarget(c, *body.RegistrationID, body.AuthType)
		if !ok {
			return
		}
	}
	ctx := c.Request.Context()
	hosts, err := a.deps.RedirectHosts(ctx)
	if err != nil {
		fail(c, err)
		return
	}
	if len(hosts) == 0 {
		httpx.ErrorL(c, 503, "授权回调域名尚未配置")
		return
	}
	now := time.Now()
	code, seconds, err := a.deps.AuthFlow.PreAuthCodeExpiry(ctx)
	if err != nil || seconds <= 0 {
		httpx.ErrorL(c, 502, "微信预授权码暂时不可用")
		return
	}
	expires := now.Add(time.Duration(min(seconds, 600)) * time.Second)
	if !time.Now().Before(expires) {
		httpx.ErrorL(c, 502, "微信预授权码已过期")
		return
	}
	id, state := rand.Text(), rand.Text()
	redirect := url.URL{Scheme: "https", Host: hosts[0], Path: "/api/v1" + callbackPath, RawQuery: "state=" + state}
	link, err := authflow.BuildAuthURL(authflow.KindMobile, a.deps.AuthFlow.ComponentAppID(), code, redirect.String(), body.AuthType)
	if err != nil {
		fail(c, err)
		return
	}
	row := scanAttempt{ExpectedAppID: expected, SessionVersion: currentUser(c).SessionVersion, Actor: currentUser(c).ID, Tenant: tenantID(c), Expires: expires, Result: scanResult{Status: "pending"}}
	raw, _ := json.Marshal(row)
	// Retain terminal results long enough for a suspended desktop to poll.
	ttl := time.Until(expires) + 10*time.Minute
	if a.deps.Cache.Set(ctx, attemptPrefix+id, string(raw), ttl) != nil || a.deps.Cache.Set(ctx, statePrefix+state, id, ttl) != nil {
		httpx.ErrorL(c, 503, "暂时无法发起扫码授权")
		return
	}
	httpx.OK(c, gin.H{"attempt_id": id, "url": link, "expires_at": expires.UTC()})
}

func (a *API) readScan(ctx context.Context, id string) (scanAttempt, error) {
	raw, ok, err := a.deps.Cache.Get(ctx, attemptPrefix+id)
	row := scanAttempt{Result: scanResult{Status: "expired"}}
	if err != nil || !ok {
		return row, err
	}
	err = json.Unmarshal([]byte(raw), &row)
	if row.Result.Status == "pending" && !time.Now().Before(row.Expires) {
		row.Result.Status = "expired"
	}
	return row, err
}

func (a *API) pollScan(c *gin.Context) {
	row, err := a.readScan(c.Request.Context(), c.Param("attempt_id"))
	if err != nil {
		httpx.ErrorL(c, 503, "暂时无法查询授权结果")
		return
	}
	if row.Actor != 0 && (row.Actor != currentUser(c).ID || row.Tenant != tenantID(c)) {
		fail(c, tenant.ErrNotFound)
		return
	}
	httpx.OK(c, row.Result)
}

func (a *API) scanCallback(c *gin.Context) {
	c.Header("Referrer-Policy", "no-referrer")
	state := c.Query("state")
	if state == "" && c.Query("auth_code") == "" {
		renderScanResult(c, c.Query("result"))
		return
	}
	status := a.finishScan(c, state, c.Query("auth_code"))
	c.Redirect(http.StatusSeeOther, "/api/v1"+callbackPath+"?result="+status)
}

func (a *API) finishScan(c *gin.Context, state, code string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 45*time.Second)
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	id, ok, err := a.deps.Cache.Get(ctx, statePrefix+state)
	if err != nil {
		return "failed"
	}
	if !ok {
		return "expired"
	}
	row, err := a.readScan(ctx, id)
	if err != nil {
		return "failed"
	}
	if row.Result.Status != "pending" {
		return row.Result.Status
	}
	// Transition the attempt itself so pollers continue to see pending while a
	// valid callback finishes at the edge of the QR code lifetime.
	if row.Processing {
		return "pending"
	}
	old, _ := json.Marshal(row)
	row.Processing = true
	row.Expires = time.Now().Add(time.Minute)
	next, _ := json.Marshal(row)
	won, err := a.deps.Cache.CompareAndSwap(ctx, attemptPrefix+id, string(old), string(next))
	if err != nil {
		return "failed"
	}
	if !won {
		latest, err := a.readScan(ctx, id)
		if err != nil {
			return "failed"
		}
		return latest.Result.Status
	}
	app, err := a.claimScan(c, row, code)
	record := oplog.Record{Actor: oplog.Actor{Type: oplog.ActorTenant, ID: row.Actor}, Target: oplog.Target{TenantID: &row.Tenant, AppID: app}, Action: string(tenantperm.AuthorizerAuthorize), IP: c.ClientIP(), RequestID: httpx.RequestID(c), CreatedAt: time.Now()}
	if err == nil {
		record.Result = oplog.ResultSuccess
		row.Result = scanResult{Status: "succeeded", AppID: app}
	} else {
		row.Result = scanResult{Status: "failed", Message: "授权未完成，请重新发起"}
		if errors.Is(err, authflow.ErrUnexpectedAppID) {
			row.Result.Message = "授权账号与注册结果不一致，请选择本次注册的小程序"
		}
		if errors.Is(err, authorizer.ErrOwnedByOther) {
			row.Result.Message = "该账号已被其他租户管理，请联系平台"
		}
	}
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	raw, _ := json.Marshal(row)
	stored := a.deps.Cache.Set(save, attemptPrefix+id, string(raw), 10*time.Minute)
	if a.deps.Oplog != nil {
		if err := a.deps.Oplog.Append(save, record); err != nil {
			a.deps.Logger.Error("扫码授权审计写入失败", "request_id", record.RequestID)
		}
	}
	if stored != nil {
		return "failed"
	}
	return row.Result.Status
}
func (a *API) claimScan(c *gin.Context, row scanAttempt, code string) (string, error) {
	ctx := c.Request.Context()
	u, err := a.deps.Accounts.GetByID(ctx, row.Actor)
	if err != nil {
		return "", err
	}
	if u.Status != account.StatusActive || (row.ExpectedAppID != "" && u.SessionVersion != row.SessionVersion) {
		return "", errDisabled
	}
	if err = a.authorizeTenant(c, row.Tenant, row.Actor, tenantperm.AuthorizerAuthorize, false); err != nil {
		return "", err
	}
	if code == "" {
		return "", authflow.ErrInvalidState
	}
	app, err := a.exchangeClaim(c, row.Tenant, row.Actor, code, row.ExpectedAppID)
	if err != nil {
		return "", err
	}
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if err = authflow.ReserveClaim(save, a.deps.Cache, code); err != nil {
		return app, err
	}
	err = a.claimExchanged(save, app, row.ExpectedAppID, row.Tenant, row.Actor, row.SessionVersion)
	if err == nil {
		a.refreshClaim(save, row.Tenant, app)
	}
	return app, err
}
