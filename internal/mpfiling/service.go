package mpfiling

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

const sendTimeout = 5 * time.Minute

var (
	ErrWeChat   = errors.New("暂时无法核实微信状态，请刷新后再试")
	ErrUnknown  = errors.New("微信提交结果待核实，请刷新查单或联系平台核对，切勿重复提交")
	ErrRejected = errors.New("微信未受理申请，请核对申请资料")
)

type WeChat interface {
	GetMPReleaseTime(context.Context, string) (int64, error)
	MPBasicInfo(context.Context, string) (*wxopen.MPBasicInfo, error)
	Categories(context.Context, string) (*wxopen.CategoryList, error)
	CheckMPName(context.Context, string, string) (*wxopen.MPNameCheck, error)
	VerifyMiniProgram(context.Context, string, wxopen.AuthData, bool) (wxopen.VerificationResult, error)
	QueryMiniProgramAuth(context.Context, string, string) (wxopen.VerificationResult, error)
	CreateICPVerifyTask(context.Context, string, bool) (wxopen.FilingVerifyTask, error)
	QueryICPVerifyTask(context.Context, string, string) (wxopen.FilingVerifyTask, error)
	SubmitAuthAndICP(context.Context, string, wxopen.CombinedData) (wxopen.CombinedResult, error)
	QueryAuthAndICP(context.Context, string, string) (wxopen.CombinedResult, error)
	ApplyFiling(context.Context, string, wxopen.FilingData) (wxopen.FilingResult, error)
	GetICPEntranceInfo(context.Context, string) (wxopen.FilingEntrance, error)
	GetOnlineICPOrder(context.Context, string) (wxopen.OnlineFilingOrder, error)
	UploadAuthMaterial(context.Context, string, string, io.Reader) (string, error)
	UploadICPMedia(context.Context, string, string, wxopen.FilingMedia, io.Reader) (string, error)
	ICPDistricts(context.Context, string) ([]wxopen.FilingDistrict, error)
	ICPCertificateTypes(context.Context, string) ([]wxopen.FilingOption, error)
	ICPSubjectTypes(context.Context, string) ([]wxopen.FilingOption, error)
	ICPApprovalTypes(context.Context, string) ([]wxopen.FilingOption, error)
	ICPServiceContentTypes(context.Context, string) ([]wxopen.FilingOption, error)
	AuthIdentityTree(context.Context, string) ([]wxopen.AuthIdentity, error)
}

type Service struct {
	*MaterialLibrary
	wx    WeChat
	token func(context.Context, string) (string, error)
	phone func(context.Context) (string, error)
}

func NewService(lib *MaterialLibrary, wx WeChat, token func(context.Context, string) (string, error), phone func(context.Context) (string, error)) *Service {
	return &Service{lib, wx, token, phone}
}

type ActionInput struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Action   string `json:"action"`
	Confirm  bool   `json:"confirm"`
	Evidence string `json:"evidence"`
}

func (svc *Service) check(ctx context.Context, s Scope, write bool) (Scope, error) {
	c, err := svc.ScopeFor(ctx, s)
	if err != nil {
		return Scope{}, err
	}
	if s.AppID == "" || c.Ownership != s.Ownership || write && (!c.Manage || !s.Manage) {
		return Scope{}, ErrScope
	}
	return c, nil
}

type permissions struct {
	auth, icp, profile, name bool
	subject                  string
}

func (svc *Service) permissions(ctx context.Context, s Scope) (permissions, error) {
	var p permissions
	var ids []byte
	var bound time.Time
	err := svc.db.QueryRowContext(ctx, `SELECT COALESCE(func_ids,JSON_ARRAY()),tenant_bound_at,COALESCE(principal_name,'')
 FROM authorizer WHERE appid=? AND tenant_id=? AND account_type=2 AND auth_status=1 AND tenant_bound_at IS NOT NULL AND (unauthorized_at IS NULL OR unauthorized_at<=tenant_bound_at)`, s.AppID, s.TenantID).Scan(&ids, &bound, &p.subject)
	if err != nil {
		return p, scopeError(err)
	}
	if strconv.FormatInt(bound.UnixMicro(), 10) != s.Ownership {
		return p, ErrScope
	}
	var values []int
	if err = json.Unmarshal(ids, &values); err != nil {
		return p, err
	}
	p.auth = slices.Contains(values, 18)
	p.icp = p.auth || slices.Contains(values, 156)
	p.profile = slices.Contains(values, 30)
	p.name = slices.Contains(values, 31)
	return p, nil
}

func (svc *Service) Options(ctx context.Context, s Scope, key string) (any, error) {
	if _, err := svc.check(ctx, s, true); err != nil {
		return nil, err
	}
	p, err := svc.permissions(ctx, s)
	if err != nil {
		return nil, err
	}
	if !p.icp || key == "identities" && !p.auth {
		return nil, ErrScope
	}
	tok, err := svc.token(ctx, s.AppID)
	if err != nil {
		return nil, ErrWeChat
	}
	var data any
	switch key {
	case "districts":
		data, err = svc.wx.ICPDistricts(ctx, tok)
	case "certificates":
		data, err = svc.wx.ICPCertificateTypes(ctx, tok)
	case "subjects":
		data, err = svc.wx.ICPSubjectTypes(ctx, tok)
	case "approvals":
		data, err = svc.wx.ICPApprovalTypes(ctx, tok)
	case "services":
		data, err = svc.wx.ICPServiceContentTypes(ctx, tok)
	case "identities":
		data, err = svc.wx.AuthIdentityTree(ctx, tok)
	default:
		return nil, ErrInvalidDraft
	}
	if err != nil {
		return nil, ErrWeChat
	}
	return data, nil
}

// 资料库只存备案主体。复用二合一主体时先取微信字典，锁定实际资料后再匹配认证类型。
func (svc *Service) SaveDraft(ctx context.Context, s Scope, in DraftInput) (Draft, error) {
	if in.Kind != "combined" || in.Reuse["subject"] == "" {
		return svc.Repository.SaveDraft(ctx, s, in)
	}
	if !s.View {
		return Draft{}, ErrScope
	}
	options, err := svc.Options(ctx, s, "subjects")
	if err != nil {
		return Draft{}, err
	}
	subjects := options.([]wxopen.FilingOption)
	if len(subjects) == 0 {
		return Draft{}, ErrWeChat
	}
	return svc.saveDraft(ctx, s, in, subjects)
}

func (svc *Service) Refresh(ctx context.Context, s Scope) (Overview, error) {
	var o Overview
	s, err := svc.check(ctx, s, false)
	if err != nil {
		return o, err
	}
	p, err := svc.permissions(ctx, s)
	if err != nil {
		return o, err
	}
	a, err := svc.current(ctx, s)
	if err != nil {
		return o, err
	}
	if a.Sending && time.Since(a.UpdatedAt) > sendTimeout+10*time.Second {
		// 进程中断时释放材料占用，但绝不推断微信未收到申请。
		a.Sending = false
		a.State, a.Reason = "unknown", ErrUnknown.Error()
		if err = svc.expireReservation(ctx, s, a); err != nil && !errors.Is(err, ErrConflict) {
			return Overview{}, err
		}
	}
	var tok string
	if p.icp || p.profile {
		tok, err = svc.token(ctx, s.AppID)
		if err != nil {
			tok = ""
			o.Warning = ErrWeChat.Error()
		}
	}
	if a.ID != 0 && (p.auth || a.Kind == "icp" && p.icp) {
		recovered, syncErr := svc.syncProgress(ctx, s, a, tok)
		if recovered {
			o.Warning = "已根据微信支付完成通知恢复审核进度，最新审核结果暂未同步，请勿重复支付。"
		} else if syncErr != nil && !errors.Is(syncErr, ErrConflict) {
			o.Warning = "微信办理进度暂未同步，当前显示上次记录。请稍后刷新，勿重复提交或支付。"
		}
	}
	o.WeChat = svc.account(ctx, s, p, tok, s.Manage && (a.ID == 0 || a.Kind == "auth" && a.State == "draft"))
	s, err = svc.check(ctx, s, false)
	if err != nil {
		return Overview{}, err
	}
	p, err = svc.permissions(ctx, s)
	if err != nil {
		return Overview{}, err
	}
	o.Manage, o.View, o.Delete = s.Manage, s.View, s.Delete
	if !s.Manage && (o.WeChat.PrincipalType == nil || *o.WeChat.PrincipalType == 0) {
		o.WeChat.Subject = mask(o.WeChat.Subject)
	}
	o.History, err = svc.history(ctx, s)
	if err != nil {
		return Overview{}, err
	}
	a, err = svc.current(ctx, s)
	if err != nil {
		return Overview{}, err
	}
	o.Blocked = map[string]string{}
	o.Actions = []string{}
	for _, kind := range []string{"combined", "auth", "annual", "icp"} {
		if reason := o.WeChat.blocked(p, kind, a.State == "refill" && a.Kind == kind, a.AuthPassed && a.Kind == kind); reason != "" {
			o.Blocked[kind] = reason
		} else if a.ID == 0 && s.Manage {
			o.Actions = append(o.Actions, kind)
		}
	}
	if a.ID != 0 {
		if !p.auth && (a.Kind != "icp" || !p.icp) {
			s.Manage = false
		}
		item := a.progress(s)
		if o.Warning != "" && a.awaitingPayment() {
			item.State, item.AuthURL, item.PayURL = "unknown", "", ""
		}
		if o.Blocked[a.Kind] != "" {
			item.Actions = slices.DeleteFunc(item.Actions, func(action string) bool { return action == "verify" || action == "submit" || action == "refill" })
		}
		o.Current = &item
	}
	return o, nil
}

func (svc *Service) Action(ctx context.Context, s Scope, in ActionInput) (Progress, error) {
	id, err := strconv.ParseInt(in.ID, 10, 64)
	if err != nil || id <= 0 || in.Revision <= 0 {
		return Progress{}, ErrInvalidDraft
	}
	s, err = svc.check(ctx, s, true)
	if err != nil {
		return Progress{}, err
	}
	if in.Action == "finish-preparation" {
		if err = svc.FinishPreparation(ctx, s, id, in.Revision); err != nil {
			return Progress{}, err
		}
		return svc.Application(ctx, s, id)
	}
	a, err := svc.current(ctx, s)
	if err != nil {
		return Progress{}, err
	}
	if a.ID != id || a.Revision != in.Revision || a.Sending {
		return Progress{}, ErrConflict
	}
	if in.Action == "resolve" {
		if err = a.resolve(s, in); err != nil {
			return Progress{}, err
		}
		return svc.closeUnknown(ctx, s, in, id)
	}
	refill := a.State == "refill"
	verify := in.Action == "verify"
	if !a.editable() || !slices.Contains(a.progress(s).Actions, in.Action) || !verify && in.Action != "submit" && in.Action != "refill" {
		return Progress{}, ErrConflict
	}
	p, err := svc.permissions(ctx, s)
	if err != nil {
		return Progress{}, err
	}
	if !p.auth && (a.Kind != "icp" || !p.icp) {
		return Progress{}, ErrScope
	}
	tok, err := svc.token(ctx, s.AppID)
	if err != nil {
		return Progress{}, ErrWeChat
	}
	account := svc.account(ctx, s, p, tok, a.Kind == "auth" && !refill)
	if reason := account.blocked(p, a.Kind, refill, a.AuthPassed); reason != "" {
		return Progress{}, invalid(reason)
	}
	if refill {
		if err = svc.confirmRefill(ctx, s, a, tok, account); err != nil {
			return Progress{}, err
		}
	}
	if err = svc.validate(ctx, a, p, account, tok); err != nil {
		return Progress{}, err
	}
	if a.hasICP() && !verify {
		a.VerifiedTask = ""
		if err = svc.verifyStatus(ctx, &a, tok); err != nil {
			return Progress{}, err
		}
		if a.verification(time.Now()) != "verified" {
			a.clearVerification()
			if err = svc.persist(ctx, s, &a, false); err != nil {
				return Progress{}, err
			}
			return Progress{}, invalid("请重新核身")
		}
	}
	original := a.State
	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	a, err = svc.reserve(sendCtx, s, id, in.Revision, "submitting")
	if err != nil {
		return Progress{}, err
	}
	a.State = original
	err = svc.send(sendCtx, s, &a, tok, verify, refill, account.phone)
	a.Sending = false
	if saveErr := svc.persist(ctx, s, &a, true); saveErr != nil {
		return Progress{}, saveErr
	}
	if err != nil {
		return Progress{}, err
	}
	return svc.Application(ctx, s, id)
}

func (svc *Service) send(ctx context.Context, s Scope, a *application, tok string, verify, refill bool, phone string) error {
	data, err := svc.materials(ctx, s, a, tok)
	if err != nil {
		return err
	}
	if err = svc.canSend(ctx, s, a); err != nil {
		return err
	}
	if verify {
		at := time.Now()
		task, err := svc.wx.CreateICPVerifyTask(ctx, tok, a.Kind == "combined")
		if err != nil || task.TaskID == "" {
			return ErrWeChat
		}
		a.clearVerification()
		a.VerifyAt, a.VerifyTaskID, a.VerifyURL = at, task.TaskID, wechatLink(task.VerifyURL)

		if !refill {
			a.State = "preparing"
		}
		return nil
	}
	if a.hasICP() {
		if a.verification(time.Now()) != "verified" {
			return invalid("核身已过期，请重新核身")
		}
		data.ICPApplets.PrincipalInfo.VerifyTaskID = a.VerifyTaskID
	}
	data.AuthData.ThirdPartyPhone = phone
	return svc.submit(ctx, tok, s.AppID, a, data, refill)
}

func (svc *Service) canSend(ctx context.Context, s Scope, a *application) error {
	_, err := svc.withDraft(ctx, s, "", func(tx *sql.Tx, locked *application) error {
		if a.Kind != "icp" && !a.AuthPassed {
			var allowed bool
			if err := tx.QueryRowContext(ctx, "SELECT COALESCE(JSON_CONTAINS(func_ids,'31'),0) FROM authorizer WHERE appid=?", s.AppID).Scan(&allowed); err != nil {
				return err
			}
			if !allowed {
				return invalid(namePermission)
			}
		}
		if !locked.Sending || locked.ID != a.ID || locked.Revision != a.Revision {
			return ErrConflict
		}
		return nil
	})
	return err
}

func (svc *Service) submit(ctx context.Context, token, appID string, a *application, data wxopen.CombinedData, refill bool) error {
	data.AuthData.PayType = 2
	at := time.Now()
	switch a.Kind {
	case "combined":
		if refill {
			if a.ProcedureID == "" {
				return ErrConflict
			}
			data.AuthData.TaskID = a.ProcedureID
		}
		r, err := svc.wx.SubmitAuthAndICP(ctx, token, data)
		if err != nil {
			return a.reject(err, r.Hints)
		}
		if r.ProcedureID == "" || refill && r.ProcedureID != a.ProcedureID {
			return a.unknown()
		}
		a.ProcedureID = r.ProcedureID
		if refill {
			a.State = "auth_review"
			if a.AuthPassed {
				a.State = "icp_review"
			}
		} else {
			a.State = "paying"
			a.PayURL = wechatLink(r.PayURL)
		}
	case "icp":
		r, err := svc.wx.ApplyFiling(ctx, token, data.FilingData)
		if err != nil {
			return a.reject(err, r.Hints)
		}
		if r.ErrCode == nil || *r.ErrCode != 0 {
			return a.unknown()
		}
		a.State = "icp_review"
	default:
		if refill {
			if a.TaskID == "" {
				return ErrConflict
			}
			data.AuthData.TaskID = a.TaskID
		}
		r, err := svc.wx.VerifyMiniProgram(ctx, token, data.AuthData, refill)
		if err != nil {
			return a.reject(err, nil)
		}
		if r.TaskID == "" || r.AppID != "" && r.AppID != appID {
			return a.unknown()
		}
		a.TaskID = r.TaskID
		if refill {
			a.State = "auth_review"
		} else {
			a.State = "authorizing"
			a.AuthURL = wechatLink(r.AuthURL)
		}
	}
	a.Refilled, a.CheckRejection = refill, refill
	a.SubmittedAt = at
	a.Hints = nil
	a.Reason = ""
	a.clearVerification()
	return nil
}

func (a *application) unknown() error {
	a.State, a.Reason = "unknown", ErrUnknown.Error()
	return ErrUnknown
}
func (a *application) reject(err error, hints []wxopen.FilingHint) error {
	var api *wxopen.APIError
	if !errors.As(err, &api) {
		return a.unknown()
	}
	switch api.ErrCode {
	case -1, 86200, 86301, 86324, 86358, 89604, 89605, 89608, 89629:
		return a.unknown()
	case 40007, 89636:
		a.Media = nil
	}
	a.Reason = fmt.Sprintf("微信未受理，错误码 %d，请核对资料", api.ErrCode)
	a.Hints = nil
	for _, h := range hints {
		a.Hints = append(a.Hints, wxopen.FilingAuditField{KeyName: h.ErrField, Error: h.ErrMsg})
	}
	return fmt.Errorf("%w（%d）", ErrRejected, api.ErrCode)
}

func (a application) recoveringRefill() bool {
	return a.Paid || a.AuthPassed || a.ProcedureID != "" || a.OrderID != "" || a.Kind == "icp" && !a.SubmittedAt.IsZero()
}

func (a application) resolveEvidence(now time.Time) []string {
	switch {
	case a.State != "unknown" || a.Sending || now.Before(a.PaymentProtectedUntil):
		return nil
	case a.pendingPayment():
		return []string{"closed_by_wechat"}
	case a.recoveringRefill():
		return []string{"not_received"}
	default:
		return []string{"not_received", "closed_by_wechat"}
	}
}

func (a *application) resolve(s Scope, in ActionInput) error {
	if !s.Platform || !in.Confirm || !slices.Contains(a.resolveEvidence(time.Now()), in.Evidence) {
		return ErrConflict
	}
	switch {
	case a.pendingPayment():
		a.State, a.Reason = "closed", "经平台与微信核实，支付超时且原订单已结束"
	case a.recoveringRefill():
		a.State, a.Reason = "refill", "经平台与微信核实，补件未受理，请按原申请继续办理"
	case in.Evidence == "not_received":
		a.State, a.Reason = "closed", "经平台与微信核实，申请未受理"
	default:
		a.State, a.Reason = "closed", "经平台与微信核实，流程已结束"
	}
	return nil
}

func (svc *Service) closeUnknown(ctx context.Context, s Scope, in ActionInput, id int64) (Progress, error) {
	a, err := svc.current(ctx, s)
	if err != nil {
		return Progress{}, err
	}
	if a.ID != id || a.Revision != in.Revision {
		return Progress{}, ErrConflict
	}
	p, err := svc.permissions(ctx, s)
	if err != nil {
		return Progress{}, err
	}
	if !p.auth && (a.Kind != "icp" || !p.icp) {
		return Progress{}, ErrScope
	}
	if a.TaskID != "" || a.ProcedureID != "" || a.Kind == "icp" {
		tok, err := svc.token(ctx, s.AppID)
		if err != nil {
			return Progress{}, ErrWeChat
		}
		if err = svc.reconcile(ctx, s, a, tok); err != nil {
			return Progress{}, err
		}
		if a.TaskID != "" && !a.Paid && (a.OrderID == "" || !a.PaymentProtectedUntil.IsZero()) {
			result, err := svc.wx.QueryMiniProgramAuth(ctx, tok, a.TaskID)
			if err != nil || result.TaskStatus == nil || result.AppID != "" && result.AppID != s.AppID || result.TaskID != "" && result.TaskID != a.TaskID {
				return Progress{}, ErrWeChat
			}
			if !a.PaymentProtectedUntil.IsZero() {
				if *result.TaskStatus != 1 || result.ApplyStatus == nil || *result.ApplyStatus != 0 || result.OrderID != nil && *result.OrderID > 0 && a.OrderID != strconv.FormatInt(*result.OrderID, 10) {
					return Progress{}, ErrConflict
				}
			} else if *result.TaskStatus != 11 && *result.TaskStatus != 14 || result.ApplyStatus != nil && *result.ApplyStatus != 0 || result.OrderID != nil && *result.OrderID > 0 {
				return Progress{}, ErrConflict
			}
		} else if a.TaskID != "" || a.ProcedureID != "" || !a.SubmittedAt.IsZero() {
			if err = svc.confirmRefill(ctx, s, a, tok, svc.account(ctx, s, p, tok, false)); err != nil {
				return Progress{}, err
			}
		}
	}
	a, err = svc.withDraft(ctx, s, "", func(tx *sql.Tx, a *application) error {
		if a.ID != id || a.Revision != in.Revision {
			return ErrConflict
		}
		if err := a.resolve(s, in); err != nil {
			return err
		}
		return svc.save(ctx, tx, s, a)
	})
	if err != nil {
		return Progress{}, err
	}
	return a.progress(s), nil
}

// 发送已占用资料，用户断线或撤权不应丢失微信回执。续授权时只跟随同一空间的同一发送。
func (svc *Service) persist(ctx context.Context, s Scope, a *application, sent bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tx, err := svc.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后事务结束
	if !sent {
		var bound time.Time
		err = tx.QueryRowContext(ctx, `SELECT tenant_bound_at FROM authorizer WHERE appid=? AND tenant_id=? AND account_type=2 AND auth_status=1 AND tenant_bound_at IS NOT NULL AND (unauthorized_at IS NULL OR unauthorized_at<=tenant_bound_at) FOR UPDATE`, s.AppID, s.TenantID).Scan(&bound)
		if err != nil {
			return scopeError(err)
		}
		if s.Ownership != strconv.FormatInt(bound.UnixMicro(), 10) {
			return ErrConflict
		}
	}
	var ownership string
	// 查单和回调保留最近办理人，避免只读刷新者被记成提交人。
	err = tx.QueryRowContext(ctx, `SELECT ownership,actor_id,platform,updated_by FROM mp_filing_application WHERE tenant_id=? AND active_appid=? AND id=? FOR UPDATE`, s.TenantID, s.AppID, a.ID).Scan(&ownership, &s.Actor, &s.Platform, &s.UpdatedBy)
	if err != nil {
		return scopeError(err)
	}
	locked, err := svc.scanApplication(tx.QueryRowContext(ctx, "SELECT "+applicationColumns+" FROM mp_filing_application WHERE id=?", a.ID))
	if err != nil {
		return err
	}
	if sent != locked.Sending || a.Reservation != locked.Reservation || !sent && (s.Ownership != ownership || a.Revision != locked.Revision) {
		return ErrConflict
	}
	if sent {
		s.Ownership, a.Revision = ownership, locked.Revision
	}
	a.redactHints()
	if err = svc.save(ctx, tx, s, a); err != nil {
		return err
	}
	return tx.Commit()
}

func (svc *Service) expireReservation(ctx context.Context, s Scope, expired application) error {
	tx, err := svc.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // Commit 后事务结束
	var revision int64
	err = tx.QueryRowContext(ctx, `SELECT revision,actor_id,platform,updated_by FROM mp_filing_application WHERE id=? AND tenant_id=? AND active_appid=? AND ownership=? AND sending=1 FOR UPDATE`, expired.ID, s.TenantID, s.AppID, s.Ownership).Scan(&revision, &s.Actor, &s.Platform, &s.UpdatedBy)
	if errors.Is(err, sql.ErrNoRows) || err == nil && revision != expired.Revision {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if err = svc.save(ctx, tx, s, &expired); err != nil {
		return err
	}
	return tx.Commit()
}
