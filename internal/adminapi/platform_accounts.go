package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/account"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/adminsession"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/platformsetting"
)

var phonePrefixPattern = regexp.MustCompile(`^[0-9]{0,11}$`)

func (a *API) listAccounts(c *gin.Context) {
	phone := c.Query("phone")
	if !phonePrefixPattern.MatchString(phone) {
		httpx.ErrorL(c, http.StatusBadRequest, "手机号前缀须为最多 11 位数字")
		return
	}
	limit, offset := listPage(c)
	rows, total, err := a.d.Accounts.List(c.Request.Context(), account.ListFilter{PhonePrefix: phone, Limit: limit, Offset: offset})
	if err != nil {
		tenantOperationError(c, err)
		return
	}
	items := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		items = append(items, gin.H{
			"account_id":    strconv.FormatInt(r.ID, 10),
			"phone":         account.MaskPhone(r.Phone),
			"nickname":      r.Nickname,
			"status":        r.Status,
			"tenant_quota":  r.TenantQuota,
			"last_login_at": r.LastLoginAt,
			"created_at":    r.CreatedAt,
			"updated_at":    r.UpdatedAt,
		})
	}
	httpx.OK(c, gin.H{"items": items, "total": total, "limit": limit, "offset": offset})
}

func (a *API) revealAccountPhone(c *gin.Context) {
	id, ok := positiveParam(c, "id")
	if !ok {
		return
	}
	customer, err := a.d.Accounts.GetByID(c.Request.Context(), id)
	if err != nil {
		tenantOperationError(c, err)
		return
	}
	actor := oplog.Actor{Type: oplog.ActorPlatform, ID: adminsession.UserID(c), Name: adminsession.Subject(c)}
	a.writeRevealedAccountPhone(c, customer, actor)
}

func (a *API) writeRevealedAccountPhone(c *gin.Context, customer *account.Account, actor oplog.Actor) {
	if a.d.Oplog == nil {
		httpx.Fail(c, http.StatusInternalServerError, "记录手机号查看失败", errors.New("operation audit writer is unavailable"))
		return
	}
	// 手机号只有在审计完成后才能返回。
	err := a.d.Oplog.Append(c.Request.Context(), oplog.Record{
		Actor:     actor,
		Action:    oplog.ActionPlatformAccountPhoneView,
		Detail:    map[string]any{"account_id": strconv.FormatInt(customer.ID, 10)},
		Result:    oplog.ResultSuccess,
		RequestID: httpx.RequestID(c),
		IP:        c.ClientIP(),
		CreatedAt: time.Now(),
	})
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "记录手机号查看失败", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, gin.H{"phone": customer.Phone})
}

func (a *API) updateAccount(c *gin.Context) {
	id, ok := positiveParam(c, "id")
	if !ok {
		return
	}
	// 使用字段表保留 tenant_quota 的「缺省」与「显式 null」之别。
	var body map[string]json.RawMessage
	if c.ShouldBindJSON(&body) != nil || len(body) != 1 {
		httpx.ErrorL(c, http.StatusBadRequest, "请选择修改状态或租户额度")
		return
	}
	ctx := c.Request.Context()
	detail := map[string]any{"account_id": strconv.FormatInt(id, 10)}
	switch {
	case body["status"] != nil:
		var status *account.Status
		if json.Unmarshal(body["status"], &status) != nil || status == nil || (*status != account.StatusActive && *status != account.StatusDisabled) {
			httpx.ErrorL(c, http.StatusBadRequest, "状态必须为 0 或 1")
			return
		}
		version, err := a.d.Accounts.SetStatus(ctx, id, *status)
		if err != nil {
			tenantOperationError(c, err)
			return
		}
		if version != nil && *status == account.StatusDisabled {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if err := a.d.UserSessions.DestroyVersion(cleanup, id, *version); err != nil {
				a.d.Logger.WarnContext(cleanup, "清理旧版租户会话失败", "account_id", id, "err", err)
			}
		}
		detail["status"] = *status
	case body["tenant_quota"] != nil:
		var quota *int
		if json.Unmarshal(body["tenant_quota"], &quota) != nil || (quota != nil && (*quota < 0 || *quota > platformsetting.MaxTenantQuota)) {
			httpx.ErrorL(c, http.StatusBadRequest, "租户额度超出允许范围")
			return
		}
		if _, err := a.d.Accounts.GetByID(ctx, id); err != nil {
			tenantOperationError(c, err)
			return
		}
		if err := a.d.Accounts.SetTenantQuota(ctx, id, quota); err != nil {
			tenantOperationError(c, err)
			return
		}
		detail["tenant_quota"] = quota
	default:
		httpx.ErrorL(c, http.StatusBadRequest, "请选择修改状态或租户额度")
		return
	}
	oplog.SetDetail(c, detail)
	httpx.NoData(c)
}

func (a *API) getSettings(c *gin.Context) {
	s, err := a.d.Settings.Get(c.Request.Context())
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "读取平台设置失败", err)
		return
	}
	httpx.OK(c, gin.H{"tenant_quota_default": s.TenantQuotaDefault, "sms_daily_limit": s.SMSDailyLimit})
}

func (a *API) updateSettings(c *gin.Context) {
	var body struct {
		TenantQuotaDefault *int `json:"tenant_quota_default"`
		SMSDailyLimit      *int `json:"sms_daily_limit"`
	}
	if c.ShouldBindJSON(&body) != nil || body.TenantQuotaDefault == nil || body.SMSDailyLimit == nil {
		httpx.ErrorL(c, http.StatusBadRequest, "请同时提供默认租户额度和每日短信上限")
		return
	}
	s := platformsetting.Settings{TenantQuotaDefault: *body.TenantQuotaDefault, SMSDailyLimit: *body.SMSDailyLimit}
	err := a.d.Settings.Update(c.Request.Context(), s)
	if errors.Is(err, platformsetting.ErrInvalid) {
		httpx.ErrorL(c, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		httpx.Fail(c, http.StatusInternalServerError, "更新平台设置失败", err)
		return
	}
	oplog.SetDetail(c, map[string]any{"tenant_quota_default": s.TenantQuotaDefault, "sms_daily_limit": s.SMSDailyLimit})
	httpx.NoData(c)
}
