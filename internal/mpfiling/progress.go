package mpfiling

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type Progress struct {
	ID              string                    `json:"id"`
	Revision        int64                     `json:"revision"`
	Kind            string                    `json:"kind"`
	State           string                    `json:"state"`
	Reason          string                    `json:"reason,omitempty"`
	UpdatedBy       string                    `json:"updated_by"`
	UpdatedAt       time.Time                 `json:"updated_at"`
	Paid            bool                      `json:"paid"`
	AuthPassed      bool                      `json:"auth_passed"`
	SMSStatus       int                       `json:"sms_verify_status,omitempty"`
	Verification    string                    `json:"verification,omitempty"`
	VerifyAt        *time.Time                `json:"verify_at,omitempty"`
	VerifyURL       string                    `json:"verify_url,omitempty"`
	AuthURL         string                    `json:"auth_url,omitempty"`
	PayURL          string                    `json:"pay_url,omitempty"`
	Actions         []string                  `json:"actions"`
	ResolveEvidence []string                  `json:"resolve_evidence,omitempty"`
	Hints           []wxopen.FilingAuditField `json:"hints,omitempty"`
	Draft           *Draft                    `json:"draft,omitempty"`
}

type Overview struct {
	Manage  bool              `json:"manage"`
	View    bool              `json:"view"`
	Delete  bool              `json:"delete"`
	Current *Progress         `json:"current,omitempty"`
	History []Progress        `json:"history"`
	WeChat  AccountStatus     `json:"wechat"`
	Actions []string          `json:"actions"`
	Blocked map[string]string `json:"blocked"`
	Warning string            `json:"warning,omitempty"`
}

func (a application) verification(now time.Time) string {
	if a.VerifyTaskID == "" {
		return ""
	}
	age := now.Sub(a.VerifyAt)
	if age >= 72*time.Hour || age >= 24*time.Hour && (a.Kind == "combined" || a.VerifiedTask != a.VerifyTaskID) {
		return "expired"
	}
	if a.VerifiedTask == a.VerifyTaskID {
		return "verified"
	}
	if a.FailedTask == a.VerifyTaskID {
		return "failed"
	}
	return "waiting"
}

func (a application) progress(s Scope) Progress {
	p := Progress{ID: strconv.FormatInt(a.ID, 10), Revision: a.Revision, Kind: a.Kind, State: a.State, Reason: a.Reason,
		UpdatedBy: a.UpdatedBy, UpdatedAt: a.UpdatedAt, Paid: a.Paid, AuthPassed: a.AuthPassed, SMSStatus: a.SMSStatus, Actions: []string{}}
	if a.Sending {
		p.State = "submitting"
		return p
	}
	now := time.Now()
	if a.editable() && a.VerifyTaskID != "" {
		p.Verification = a.verification(now)
		p.VerifyAt = &a.VerifyAt
	}
	if !s.Manage {
		return p
	}
	p.Hints = a.Hints
	if s.Platform {
		p.ResolveEvidence = a.resolveEvidence(now)
		if len(p.ResolveEvidence) > 0 {
			p.Actions = append(p.Actions, "resolve")
		}
	}
	if a.editable() {
		d := a.draft(s)
		p.Draft = &d
		if a.State == "draft" {
			p.Actions = append(p.Actions, "delete")
		}
		if a.State == "preparing" {
			p.Actions = append(p.Actions, "finish-preparation")
		}
		if a.hasICP() && p.Verification != "verified" {
			if p.Verification == "waiting" {
				p.VerifyURL = a.VerifyURL
			} else {
				p.Actions = append(p.Actions, "verify")
			}
		} else if a.State == "refill" {
			p.Actions = append(p.Actions, "refill")
		} else {
			p.Actions = append(p.Actions, "submit")
		}
	}
	if !a.Paid && now.Before(a.SubmittedAt.Add(24*time.Hour)) {
		if a.State == "authorizing" || a.State == "paying" {
			p.AuthURL = a.AuthURL
		}
		if a.State == "paying" {
			p.PayURL = a.PayURL
		}
	}
	return p
}

func (a application) hasICP() bool { return a.Kind == "combined" || a.Kind == "icp" }

func wechatLink(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || !strings.HasSuffix(u.Hostname(), ".weixin.qq.com") {
		return ""
	}
	return raw
}

func (a *application) verifyResult(r wxopen.FilingVerifyTask) {
	if r.IsFinish == nil || !*r.IsFinish || r.FaceStatus == nil || a.VerifyTaskID == "" || a.VerifiedTask == a.VerifyTaskID {
		return
	}
	if *r.FaceStatus == 2 {
		a.FailedTask = a.VerifyTaskID
		return
	}
	if *r.FaceStatus != 3 {
		return
	}
	if a.Kind == "combined" && !a.AuthPassed {
		if r.AlongWithAuthResult == nil || *r.AlongWithAuthResult != 9 {
			return
		}
		a.SMSVerified = true
	}
	a.VerifiedTask = a.VerifyTaskID
	a.VerifyURL = ""
}

func (a application) pendingPayment() bool {
	return a.TaskID != "" && !a.Paid && !a.PaymentProtectedUntil.IsZero()
}

func (a *application) transition(next, reason string) bool {
	review := next == "auth_review" || next == "auth_passed" || next == "icp_review" || next == "bureau_review"
	switch a.State {
	case "passed", "failed", "discarded", "closed", "draft", "preparing":
		return false
	case "unknown":
		// 支付超时后原单可能已付款并打回。补件提交超时则不能拿旧驳回解除占用。
		if next == "refill" && !a.pendingPayment() {
			return false
		}
	case "refill":
		if next != "passed" && next != "failed" && next != "refill" && (!a.Refilled || !review) {
			return false
		}
	case "bureau_review":
		if next == "icp_review" {
			return false
		}
	}
	if a.AuthPassed && (next == "auth_review" || next == "paid") || a.Paid && (next == "paying" || next == "authorizing") || a.State == "paying" && next == "authorizing" {
		return false
	}
	// 补件回执可能先于查单状态生效。第一次回显驳回时再查一次，
	// 已确认新审核后即便原因相同也允许重新补件。
	if next == "refill" && a.CheckRejection {
		a.CheckRejection = false
		return false
	}
	if review {
		a.Refilled, a.CheckRejection = false, false
	}
	if next != "bureau_review" {
		a.SMSStatus = 0
	}
	if next == "paying" && !a.hasICP() && a.PaymentProtectedUntil.IsZero() {
		a.PaymentProtectedUntil = time.Now().Add(6 * time.Hour)
	}
	if next == "paid" || next == "auth_review" || next == "refill" && a.Kind != "icp" {
		a.Paid = true
		a.PaymentProtectedUntil = time.Time{}
	}
	if next != "paying" && next != "authorizing" {
		a.AuthURL, a.PayURL = "", ""
	}
	if next != "refill" {
		a.Hints = nil
	}
	a.State, a.Reason = next, reason
	return true
}

func (a *application) authResult(r wxopen.VerificationResult) {
	if r.OrderID != nil && *r.OrderID > 0 {
		a.OrderID = strconv.FormatInt(*r.OrderID, 10)
	}
	if r.ApplyStatus != nil && *r.ApplyStatus != 0 {
		switch *r.ApplyStatus {
		case 1:
			a.transition("paying", "")
		case 2:
			a.transition("auth_review", "")
		case 3:
			if a.transition("refill", "认证被打回，请补正") {
				a.authHint(r.RefillReason)
			}
		case 4:
			a.transition("passed", "认证通过")
		case 5:
			a.transition("failed", failureReason(r.FailReason))
		}
		return
	}
	if r.TaskStatus == nil {
		return
	}
	switch *r.TaskStatus {
	case 1, 2:
		if a.Paid {
			return
		}
		if a.State == "paying" || a.OrderID != "" || !a.PaymentProtectedUntil.IsZero() {
			if a.PaymentProtectedUntil.IsZero() {
				a.PaymentProtectedUntil = time.Now().Add(6 * time.Hour)
			}
			a.transition("unknown", "支付状态待核实，请在支付保护期结束后由平台核对原订单")
		} else {
			a.transition("failed", map[int]string{1: "授权任务已超时", 2: "管理员拒绝授权"}[*r.TaskStatus])
		}
	case 11, 14:
		if a.OrderID == "" && !a.Paid {
			a.transition("unknown", "核验或创建订单失败，请平台核对")
		}
	case 15:
		a.transition("paying", "")
	case 0, 3, 4, 5, 6, 7, 8, 9:
		if a.transition("authorizing", "") && r.AuthURL != "" {
			a.AuthURL = wechatLink(r.AuthURL)
		}
	}
}

func (a *application) authHint(raw string) {
	a.Hints = nil
	if raw != "" {
		a.Hints = []wxopen.FilingAuditField{{KeyName: "认证", Error: raw}}
	}
}

func (a *application) combinedResult(r wxopen.CombinedResult) {
	if r.ProcedureStatus == nil {
		return
	}
	if r.OrderID != nil && *r.OrderID > 0 {
		a.OrderID = strconv.FormatInt(*r.OrderID, 10)
	}
	n := *r.ProcedureStatus
	switch n {
	case 15:
		a.transition("paying", "")
	case 16:
		if a.State != "auth_review" {
			a.transition("paid", "")
		}
	case 17:
		a.transition("auth_review", "")
	case 18:
		if !a.AuthPassed && a.transition("refill", "认证被打回，请补正") {
			a.authHint(r.RefillReason)
		}
	case 19:
		if !a.AuthPassed && a.transition("auth_passed", "认证通过，等待备案") {
			a.Paid, a.AuthPassed = true, true
		}
	case 20:
		if !a.AuthPassed {
			a.transition("failed", failureReason(r.FailReason))
		}
	case 21, 22, 23, 24, 25:
		var audit wxopen.FilingAudit
		if r.ICPAudit != nil {
			audit = *r.ICPAudit
		}
		if a.auditResult(n-20, audit) {
			a.Paid, a.AuthPassed = true, true
		}
	case 26:
		a.transition("passed", "认证和备案通过")
	case 27, 28, 29:
		a.transition("failed", map[int]string{27: "联合流程已过期", 28: "联合流程已终止", 29: "备案已撤回"}[n])
	}
}

func (a *application) icpResult(r wxopen.FilingEntrance) {
	if r.Status != nil && *r.Status >= 2 && *r.Status <= 6 {
		a.auditResult(*r.Status, r.FilingAudit)
	}
}
func (a *application) auditResult(n int, audit wxopen.FilingAudit) bool {
	switch n {
	case 1, 3, 5:
		if a.State == "bureau_review" && n != 5 {
			return false
		}
		if !a.transition("refill", map[int]string{1: "创建备案审核单失败", 3: "备案平台审核驳回", 5: "管局审核驳回"}[n]) {
			return false
		}
		a.Hints = audit.AuditData
		for _, h := range audit.Hints {
			a.Hints = append(a.Hints, wxopen.FilingAuditField{KeyName: h.ErrField, Error: h.ErrMsg})
		}
		return true
	case 2:
		return a.transition("icp_review", "")
	case 4:
		if !a.transition("bureau_review", "") {
			return false
		}
		if audit.SMSVerifyStatus != nil && *audit.SMSVerifyStatus >= 1 && *audit.SMSVerifyStatus <= 3 && a.SMSStatus != 2 && (a.SMSStatus != 3 || *audit.SMSVerifyStatus == 2) {
			a.SMSStatus = *audit.SMSVerifyStatus
		}
		return true
	case 6:
		return a.transition("passed", "备案通过")
	}
	return false
}

// 以微信实时查单为准。账号、归属、任务号及版本必须仍匹配。
func (svc *Service) reconcile(ctx context.Context, s Scope, a application, token string) error {
	if a.Sending || a.State == "draft" {
		return nil
	}
	before := a
	switch {
	case a.Kind == "combined" && a.ProcedureID != "":
		r, err := svc.wx.QueryAuthAndICP(ctx, token, a.ProcedureID)
		if err != nil || r.ProcedureStatus == nil || r.ProcedureID != "" && r.ProcedureID != a.ProcedureID {
			return ErrWeChat
		}
		a.combinedResult(r)
	case a.TaskID != "":
		r, err := svc.wx.QueryMiniProgramAuth(ctx, token, a.TaskID)
		if err != nil {
			return authQueryError(err)
		}
		if r.AppID != "" && r.AppID != s.AppID || r.TaskID != "" && r.TaskID != a.TaskID {
			return errAuthMismatch
		}
		// 任务 12 表示审核单已创建，缺失审核单状态时不能继续引导授权或付款。
		if r.TaskStatus == nil && r.ApplyStatus == nil ||
			r.TaskStatus != nil && *r.TaskStatus == 12 && (r.ApplyStatus == nil || *r.ApplyStatus == 0) {
			return authQueryError(nil)
		}
		a.authResult(r)
	case a.Kind == "icp" && a.State != "preparing":
		r, err := svc.wx.GetICPEntranceInfo(ctx, token)
		if err != nil || r.Status == nil {
			return ErrWeChat
		}
		a.icpResult(r)
	}
	// 通知过期前可能已核验成功但通知遗失；单办任务三天内仍可按原号查证。
	if a.editable() && (a.verification(time.Now()) == "waiting" || a.Kind == "icp" && a.verification(time.Now()) == "expired" && time.Since(a.VerifyAt) < 72*time.Hour) {
		if err := svc.verifyStatus(ctx, &a, token); err != nil {
			return err
		}
	}
	a.redactHints()
	if reflect.DeepEqual(before, a) {
		return nil
	}
	return svc.persist(ctx, s, &a, false)
}

func (svc *Service) verifyStatus(ctx context.Context, a *application, token string) error {
	r, err := svc.wx.QueryICPVerifyTask(ctx, token, a.VerifyTaskID)
	if err != nil {
		var api *wxopen.APIError
		if errors.As(err, &api) && api.ErrCode == 1 {
			a.clearVerification()
			return nil
		}
		return ErrWeChat
	}
	if r.TaskID != "" && r.TaskID != a.VerifyTaskID || r.IsFinish == nil {
		return ErrWeChat
	}
	a.verifyResult(r)
	return nil
}

func (svc *Service) current(ctx context.Context, s Scope) (application, error) {
	a, err := svc.scanApplication(svc.db.QueryRowContext(ctx, "SELECT "+applicationColumns+" FROM mp_filing_application WHERE tenant_id=? AND active_appid=? AND ownership=?", s.TenantID, s.AppID, s.Ownership))
	if errors.Is(err, sql.ErrNoRows) {
		return application{}, nil
	}
	return a, err
}

func (svc *Service) Application(ctx context.Context, s Scope, id int64) (Progress, error) {
	current, err := svc.check(ctx, s, false)
	if err != nil {
		return Progress{}, err
	}
	a, err := svc.scanApplication(svc.db.QueryRowContext(ctx, "SELECT "+applicationColumns+" FROM mp_filing_application WHERE tenant_id=? AND appid=? AND ownership=? AND id=?", s.TenantID, s.AppID, s.Ownership, id))
	if err != nil {
		return Progress{}, scopeError(err)
	}
	p, err := svc.permissions(ctx, current)
	if err != nil {
		return Progress{}, err
	}
	if !p.auth && (a.Kind != "icp" || !p.icp) {
		current.Manage = false
	}
	return a.progress(current), nil
}

func (svc *Service) history(ctx context.Context, s Scope) ([]Progress, error) {
	rows, err := svc.db.QueryContext(ctx, `SELECT id,revision,kind,state,reason,updated_by,updated_at FROM mp_filing_application WHERE tenant_id=? AND appid=? AND ownership=? AND active_appid IS NULL ORDER BY updated_at DESC,id DESC`, s.TenantID, s.AppID, s.Ownership)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // 只读游标
	list := []Progress{}
	for rows.Next() {
		var p Progress
		if err = rows.Scan(&p.ID, &p.Revision, &p.Kind, &p.State, &p.Reason, &p.UpdatedBy, &p.UpdatedAt); err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// 微信错误提示可能复述用户录入值。只将处理后可用于定位字段的提示放进加密快照。
var privateHint = regexp.MustCompile(`(?i)https?://[^\s]+|[a-z0-9_.+-]+@[a-z0-9.-]+|[a-z0-9_-]*[0-9]{5,}[a-z0-9_-]*`)

func (a application) redact(raw string) string {
	raw = privateHint.ReplaceAllString(raw, "****")
	f := a.Form
	hidden := secrets(&f)
	sub, app, contact := f.ICPSubject, f.ICPApplets, f.AuthData.ContactInfo
	for _, v := range []string{contact.Name, contact.Email, sub.BaseInfo.Name, sub.BaseInfo.Address, sub.OrganizeInfo.CertificateAddress, sub.PrincipalInfo.Name, app.PrincipalInfo.Name, a.TaskID, a.ProcedureID, a.OrderID, a.VerifyTaskID} {
		if v != "" {
			raw = strings.ReplaceAll(raw, v, "****")
		}
	}
	if legal := sub.LegalPersonInfo; legal != nil && legal.Name != "" {
		raw = strings.ReplaceAll(raw, legal.Name, "****")
	}

	for _, value := range hidden {
		if len(*value) > 3 {
			raw = strings.ReplaceAll(raw, *value, "****")
		}
	}
	return raw
}

// 终态摘要会在删除资料后继续留存。微信自由文本可能包含已经无法比对的旧姓名、地址，
// 因此只保留可识别的原因类别，绝不拼入微信原文。
func failureReason(raw string) string {
	const failed = "认证最终失败"
	for _, reason := range []string{
		"证件过期", "证件已过期", "证件无效", "证件不清晰", "主体不一致", "主体信息不一致", "主体资质不符",
		"材料不完整", "材料不齐全", "材料不符合要求", "名称不符合要求", "名称不合规", "名称侵权",
		"联系不上", "无法联系", "申请已经超期", "申请超期", "超时未补充材料", "逾期未补充材料", "审核超时",
	} {
		if strings.Contains(raw, reason) {
			return failed + "，" + reason
		}
	}
	if strings.TrimSpace(raw) != "" {
		return failed + "，请向微信核实具体原因"
	}
	return failed
}

// 资料替换或删除后无法再用当前表单比对微信返回的旧值，只保留受控的字段定位。
func hintLabel(key string) string {
	switch {
	case strings.Contains(key, "legal_person"), strings.Contains(key, "法人"):
		return "法人"
	case strings.Contains(key, "principal"), strings.Contains(key, "负责人"),
		strings.Contains(key, "emergency_contact"), strings.Contains(key, "紧急联系人"):
		if strings.Contains(key, "applet") || strings.Contains(key, "小程序") {
			return "小程序负责人"
		}
		if strings.Contains(key, "subject") || strings.Contains(key, "主体") {
			return "主体负责人"
		}
		return "负责人"
	case strings.Contains(key, "contact"), strings.Contains(key, "联系人"):
		return "认证联系人"
	case strings.Contains(key, "subject"), strings.Contains(key, "主体"), strings.Contains(key, "license"), strings.Contains(key, "营业执照"):
		return "主体资料"
	case strings.Contains(key, "认证"):
		return "认证"
	default:
		return "备案"
	}
}

func (a *application) redactHints() {
	if a.RestrictHints {
		var safe []wxopen.FilingAuditField
		for _, h := range a.Hints {
			hint := wxopen.FilingAuditField{KeyName: hintLabel(h.KeyName), Error: "请核对并补正资料", Suggest: "资料已变更，请向微信核实具体原因"}
			if !slices.Contains(safe, hint) {
				safe = append(safe, hint)
			}
		}
		a.Hints = safe
		return
	}
	for i, h := range a.Hints {
		a.Hints[i] = wxopen.FilingAuditField{KeyName: a.redact(h.KeyName), Error: a.redact(h.Error), Suggest: a.redact(h.Suggest)}
	}
}
