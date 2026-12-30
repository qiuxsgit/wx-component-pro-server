package mpfiling

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var errAuthMismatch = fmt.Errorf("%w（认证查单账号或任务不匹配）", ErrWeChat)

// 只保留可定位的分类和错误码，不记录微信响应、链接、任务号或异常原文。
func authQueryError(err error) error {
	var api *wxopen.APIError
	var field *json.UnmarshalTypeError
	var timeout interface{ Timeout() bool }
	reason := "请求或响应异常"
	switch {
	case err == nil:
		reason = "缺少状态"
	case errors.As(err, &api):
		reason = fmt.Sprintf("微信错误码 %d", api.ErrCode)
	case errors.As(err, &field):
		reason = "字段类型异常 " + field.Field
	case errors.As(err, &timeout) && timeout.Timeout():
		reason = "请求超时"
	}
	return fmt.Errorf("%w（认证查单%s）", ErrWeChat, reason)
}

func (a application) awaitingPayment() bool {
	return (a.Kind == "annual" || a.Kind == "auth") && (a.State == "authorizing" || a.State == "paying") && !a.Sending && !a.Paid && a.TaskID != "" && !a.SubmittedAt.IsZero()
}

func (a application) matchesPaidNotice(appID string, raw []byte) bool {
	var n struct {
		InfoType string `xml:"InfoType"`
		Created  int64  `xml:"CreateTime"`
		AppID    string `xml:"appid"`
		TaskID   string `xml:"taskid"`
		Task     int    `xml:"task_status"`
		Apply    int    `xml:"apply_status"`
	}
	return a.awaitingPayment() && xml.Unmarshal(raw, &n) == nil && n.InfoType == notifyAuth && n.AppID == appID && n.TaskID == a.TaskID &&
		n.Created >= a.SubmittedAt.Unix() && n.Task == 12 && n.Apply == 2
}

// 微信回调在路由前已经过验签、解密和落库。新通知和历史失败流水走同一条恢复路径。
func (svc *Service) recoverAuthPayment(ctx context.Context, appID string, a *application) (bool, error) {
	if !a.awaitingPayment() {
		return false, nil
	}
	rows, err := svc.db.QueryContext(ctx, `SELECT payload FROM callback_event WHERE source=? AND info_type=? AND raw_encrypted<>'' AND received_at>=? ORDER BY received_at DESC`, callback.SourceComponent, notifyAuth, a.SubmittedAt)
	if err != nil {
		return false, err
	}
	defer rows.Close() //nolint:errcheck // 只读游标
	for rows.Next() {
		var payload []byte
		if err = rows.Scan(&payload); err != nil {
			return false, err
		}
		var event struct{ Raw []byte }
		if json.Unmarshal(payload, &event) == nil && a.matchesPaidNotice(appID, event.Raw) {
			return a.transition("auth_review", ""), nil
		}
	}
	return false, rows.Err()
}

// 仅刷新和处理通知可以恢复支付。人工关闭仍须实时查单。
func (svc *Service) syncProgress(ctx context.Context, s Scope, a application, token string) (bool, error) {
	var err error
	if token == "" {
		err = fmt.Errorf("%w（获取授权方令牌失败）", ErrWeChat)
	} else {
		err = svc.reconcile(ctx, s, a, token)
	}
	if !errors.Is(err, ErrWeChat) || (a.Kind != "annual" && a.Kind != "auth") {
		return false, err
	}
	slog.WarnContext(ctx, "mp_filing.queryauth", "application_id", a.ID, "error", err.Error())
	if errors.Is(err, errAuthMismatch) {
		return false, err
	}
	ok, readErr := svc.recoverAuthPayment(ctx, s.AppID, &a)
	if readErr != nil {
		return false, readErr
	}
	if !ok {
		return false, err
	}
	if err = svc.persist(ctx, s, &a, false); err != nil {
		return false, err
	}
	return true, nil
}
