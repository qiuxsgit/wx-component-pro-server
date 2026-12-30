package mpregistration

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func (s *Service) StartDirect(ctx context.Context, actor Actor, input DirectInput) (StartResult, error) {
	if err := input.normalize(); err != nil {
		return StartResult{}, err
	}
	d := directData{Input: input}
	sealed, err := s.seal(d)
	if err != nil {
		return StartResult{}, err
	}
	phone, err := s.deps.Phone(ctx)
	if err != nil {
		return StartResult{}, err
	}
	token, err := s.deps.ComponentToken(ctx)
	if err != nil {
		return StartResult{}, ErrPlatform
	}
	id, conflict, err := s.deps.Store.insertDirect(ctx, actor, input, sealed)
	if err != nil || conflict != nil {
		return StartResult{Conflict: conflict}, err
	}
	// Once persisted, complete the submission even if the browser disconnects.
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	req := d.request(false)
	req.Phone = phone
	reply, callErr := s.call(work, token, req)
	status, msg := Awaiting, "等待法人在微信中完成核验"
	if callErr != nil {
		status, msg = createError(callErr)
	} else if req.Personal {
		d.TaskID = reply.TaskID
		if validVerificationURL(reply.AuthorizeURL) {
			d.URL = reply.AuthorizeURL
		}
		status, msg = personalReply(reply)
		if status == Awaiting && (d.TaskID == "" || d.URL == "") {
			status, msg = Unknown, "未收到有效的核验入口，请核实微信任务"
		}
		sealed, err = s.seal(d)
		if err != nil {
			return StartResult{}, err
		}
	}
	if err = s.deps.Store.updateProgress(work, id, Processing, status, msg, sealed, "微信"); err != nil {
		return StartResult{}, err
	}
	a, err := s.Get(work, actor, id)
	return StartResult{Attempt: &a}, err
}

func (d directData) request(query bool) wxopen.RegistrationRequest {
	i := d.Input
	return wxopen.RegistrationRequest{Personal: i.Kind == Personal, Query: query, Name: i.Name, Code: i.Code, CodeType: i.CodeType, LegalPersonaName: i.LegalPersonaName, LegalPersonaWechat: i.LegalPersonaWechat, WXUser: i.WXUser, TaskID: d.TaskID}
}
func (s *Service) call(ctx context.Context, token string, req wxopen.RegistrationRequest) (wxopen.RegistrationResponse, error) {
	request, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	return s.deps.Direct.RegisterMiniProgram(request, token, req)
}
func validVerificationURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "https" && u.User == nil && strings.HasSuffix(u.Hostname(), ".weixin.qq.com")
}
func personalReply(reply wxopen.RegistrationResponse) (Status, string) {
	if reply.Status == nil {
		return Unknown, "未收到微信任务状态，请稍后核实"
	}
	return personalProgress(*reply.Status)
}
func createError(err error) (Status, string) {
	var api *wxopen.APIError
	if errors.As(err, &api) {
		switch api.ErrCode {
		case 89249, 89251, 89252:
			return Unknown, "微信已有在办任务，请等待核验结果"
		case 86032, 86034, 86036, 61070, 86004:
			return Failed, "请核对微信号与实名信息，不能使用手机号或昵称"
		case 89248, 89255:
			return Failed, "企业代码或类型无效，请对照营业执照核对"
		case 86033, 89254, 86031, 86040:
			return Failed, "微信拒绝了当前平台的注册请求，请联系平台核实权限"
		case 91030, 45009, 45011:
			return Failed, "已达到微信调用限额，请稍后再办理"
		case 40001, 40014, 86030, 89253:
			return Failed, fmt.Sprintf("微信拒绝申请，请联系平台核实参数或凭证（%d）", api.ErrCode)
		}
	}
	return Unknown, "提交结果待核实，请勿重复注册"
}

func (s *Service) Refresh(ctx context.Context, actor Actor, id int64) (Attempt, error) {
	row, err := s.deps.Store.get(ctx, actor, id)
	if err != nil {
		return Attempt{}, err
	}
	if row.Kind != Official && row.status() == Partial && row.Recovery == authorizeExisting {
		if err = s.RecoverAuthorized(ctx, row.AppID); err != nil {
			return Attempt{}, err
		}
	}
	if row.Kind == Official || row.AppID != "" || !pending(row.Status) {
		return s.Get(ctx, actor, id)
	}
	d, err := s.readData(ctx, id)
	if err != nil {
		return Attempt{}, err
	}
	if d.Input.Kind == Personal && d.TaskID == "" {
		return Attempt{}, fmt.Errorf("%w：缺少微信任务号，请联系平台核实", ErrNotReady)
	}
	if err = s.deps.Store.reserveQuery(ctx, id); err != nil {
		return Attempt{}, err
	}
	token, err := s.deps.ComponentToken(ctx)
	if err != nil {
		return Attempt{}, ErrPlatform
	}
	res, callErr := s.call(ctx, token, d.request(true))
	var api *wxopen.APIError
	var status Status
	var message, seal string
	switch {
	case callErr == nil && row.Kind == Personal:
		if res.TaskID != "" && res.TaskID != d.TaskID {
			return Attempt{}, ErrNotReady
		}
		status, message = personalReply(res)
		if status == Awaiting && !validVerificationURL(d.URL) && !validVerificationURL(res.AuthorizeURL) {
			status, message = Unknown, "未收到有效的核验入口，请核实微信任务"
		}
		if status == Awaiting && validVerificationURL(res.AuthorizeURL) && res.AuthorizeURL != d.URL {
			d.URL = res.AuthorizeURL
			seal, err = s.seal(d)
			if err != nil {
				return Attempt{}, err
			}
		}
	case callErr == nil:
		status, message = Processing, "微信已受理，请等待注册结果通知"
	case errors.As(callErr, &api):
		switch api.ErrCode {
		case 89251:
			status, message = Awaiting, "等待法人在微信中完成核验"
		case 89252:
			status, message = Processing, "微信正在核实企业和法人信息"
		case 89250, 1:
			status, message = Unknown, "暂未查到微信任务，需核实注册结果"
		default:
			return Attempt{}, fmt.Errorf("%w：微信查询失败（%d），请稍后重试", ErrNotReady, api.ErrCode)
		}
	default:
		return Attempt{}, ErrNotReady
	}
	if err = s.deps.Store.updateProgress(ctx, id, row.Status, status, message, seal, actorLabel(actor)); err != nil {
		return Attempt{}, err
	}
	return s.Get(ctx, actor, id)
}

func pending(status Status) bool {
	return status == Awaiting || status == Processing || status == Unknown
}

var wechatAppID = regexp.MustCompile(`^wx[0-9a-zA-Z]{16}$`)

// Resolve records a platform finding. A supplied AppID is never sufficient proof of ownership.
func (s *Service) Resolve(ctx context.Context, actor Actor, id int64, in Resolution) (Attempt, error) {
	in.Evidence = strings.TrimSpace(in.Evidence)
	in.AppID = strings.TrimSpace(in.AppID)
	if !actor.Platform || in.Created == nil || in.Evidence == "" || len([]rune(in.Evidence)) > 500 {
		return Attempt{}, ErrInvalid
	}
	row, err := s.deps.Store.get(ctx, actor, id)
	if err != nil {
		return Attempt{}, err
	}
	if row.Kind == Official || row.status() != Unknown || row.AppID != "" {
		return Attempt{}, ErrConflict
	}
	status, recovery, msg := Failed, "", "平台已核实微信未创建，可重新发起"
	if *in.Created {
		if !wechatAppID.MatchString(in.AppID) {
			return Attempt{}, fmt.Errorf("%w：请核对小程序 AppID", ErrInvalid)
		}
		status, recovery, msg = Partial, authorizeExisting, "平台已核实微信创建结果，请核对原账号授权"
	} else if in.AppID != "" {
		return Attempt{}, ErrInvalid
	}
	evidence, err := s.deps.Box.Seal(in.Evidence)
	if err != nil {
		return Attempt{}, err
	}
	res, err := s.deps.Store.db.ExecContext(ctx, `UPDATE mp_registration_attempt SET status=?,recovery=?,message=?,registration_appid=?,
 resolution=?,events=JSON_ARRAY_APPEND(COALESCE(events,JSON_ARRAY()),'$',CAST(? AS JSON)),updated_at=NOW(6)
 WHERE id=? AND tenant_id=? AND status=? AND registration_appid='' AND resolution IS NULL`,
		status, recovery, msg, in.AppID, evidence, eventJSON(actorLabel(actor), msg), id, actor.TenantID, row.Status)
	if err != nil {
		return Attempt{}, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return Attempt{}, err
	}
	if n != 1 {
		return Attempt{}, ErrConflict
	}
	return s.Get(ctx, actor, id)
}
