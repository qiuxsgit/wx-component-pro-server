package mpfiling

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
)

const (
	notifyAuth     = "notify_3rd_wxa_auth"
	notifyAnnual   = "notify_3rd_wxa_wxverify"
	notifyCombined = "notify_3rd_wxa_auth_and_icp"
	notifyVerify   = "notify_icpfiling_verify_result"
	notifyICP      = "notify_apply_icpfiling_result"
)

func (svc *Service) Register(p *callback.Pipeline) {
	for _, name := range []string{notifyAuth, notifyAnnual, notifyCombined, notifyVerify, notifyICP} {
		p.Register(name, svc)
	}
}

type notice struct{ appID, task string }

func parseNotice(m *callback.Message) (notice, error) {
	var fields struct {
		App       string `xml:"appid"`
		VerifyApp string `xml:"verify_appid"`
		ICPApp    string `xml:"authorizer_appid" json:"authorizer_appid"`
		Auth      string `xml:"taskid"`
		Task      string `xml:"task_id"`
		Procedure string `xml:"procedure_id"`
		Stage     int    `xml:"procedure_status"`
	}
	var err error
	if m.InfoType == notifyICP && bytes.HasPrefix(bytes.TrimSpace(m.Raw), []byte("{")) {
		err = json.Unmarshal(m.Raw, &fields)
	} else {
		err = xml.Unmarshal(m.Raw, &fields)
	}
	if err != nil {
		return notice{}, callback.Skip("无法识别办理通知")
	}
	var n notice
	switch m.InfoType {
	case notifyAuth:
		n = notice{fields.App, fields.Auth}
	case notifyAnnual:
		n.appID = fields.App
	case notifyCombined:
		n = notice{fields.App, fields.Procedure}
		// 微信认证通过示例仅给 taskid，不能把认证任务号当作联合流程号。
		if n.appID != "" && n.task == "" && fields.Stage == 19 && fields.Auth != "" {
			return n, nil
		}
	case notifyVerify:
		n = notice{fields.VerifyApp, fields.Task}
	case notifyICP:
		n.appID = fields.ICPApp
	}
	if n.appID == "" || n.task == "" && m.InfoType != notifyAnnual && m.InfoType != notifyICP {
		return notice{}, callback.Skip("缺少账号或任务号")
	}
	return n, nil
}

// 通知仅触发查单，不复制事件内容。无任务号的备案结果不直接更新任何申请。
func (svc *Service) Handle(ctx context.Context, m *callback.Message) error {
	n, err := parseNotice(m)
	if err != nil {
		return err
	}
	s := Scope{AppID: n.appID, UpdatedBy: "微信回调"}
	var bound time.Time
	err = svc.db.QueryRowContext(ctx, `SELECT tenant_id,tenant_bound_at FROM authorizer WHERE appid=? AND CAST(appid AS BINARY)=? AND tenant_id IS NOT NULL AND tenant_bound_at IS NOT NULL AND account_type=2 AND auth_status=1 AND (unauthorized_at IS NULL OR unauthorized_at<=tenant_bound_at)`, n.appID, n.appID).Scan(&s.TenantID, &bound)
	if errors.Is(err, sql.ErrNoRows) {
		return callback.Skip("账号未绑定或未授权")
	}
	if err != nil {
		return err
	}
	if m.CreateTime > 0 && m.CreateTime < bound.Unix() {
		return callback.Skip("历史绑定通知")
	}
	s.Ownership = strconv.FormatInt(bound.UnixMicro(), 10)
	p, err := svc.permissions(ctx, s)
	if err != nil {
		return err
	}
	if m.InfoType == notifyAnnual {
		// 年审提醒不含申请任务号；仅校准账号状态，页面每次打开同样查微信。
		if !p.profile {
			return callback.Skip("缺少基本信息权限")
		}
		tok, err := svc.token(ctx, s.AppID)
		if err != nil {
			return ErrWeChat
		}
		info, err := svc.wx.MPBasicInfo(ctx, tok)
		if err != nil || info == nil || info.AppID != s.AppID {
			return ErrWeChat
		}
		return nil
	}
	a, err := svc.current(ctx, s)
	if err != nil {
		return err
	}
	if a.ID == 0 || !p.auth && (!p.icp || a.Kind != "icp") {
		return callback.Skip("未匹配在办申请或权限集")
	}
	if a.Sending {
		return ErrWeChat
	}
	switch m.InfoType {
	case notifyAuth:
		if a.TaskID != n.task {
			return callback.Skip("认证任务不匹配")
		}
	case notifyCombined:
		if a.Kind != "combined" || a.ProcedureID == "" || n.task != "" && a.ProcedureID != n.task {
			return callback.Skip("联合流程不匹配")
		}
	case notifyVerify:
		if a.VerifyTaskID != n.task {
			return callback.Skip("核身任务不匹配")
		}
	case notifyICP:
		if !a.hasICP() {
			return callback.Skip("非备案申请")
		}
	}
	tok, err := svc.token(ctx, s.AppID)
	if err != nil {
		return ErrWeChat
	}
	if err = svc.reconcile(ctx, s, a, tok); errors.Is(err, ErrConflict) || errors.Is(err, ErrScope) {
		return callback.Skip("申请已更新")
	}
	return err
}
