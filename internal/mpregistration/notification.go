package mpregistration

import (
	"context"
	"encoding/xml"
	"errors"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
)

const NotifyRegistration = "notify_third_fasteregister"

type notice struct {
	AppID  string `xml:"appid"`
	Code   string `xml:"auth_code"`
	Status *int   `xml:"status"`
	TaskID string `xml:"taskid"`
	Info   struct {
		Name     string `xml:"name"`
		Code     string `xml:"code"`
		CodeType int    `xml:"code_type"`
		Legal    string `xml:"legal_persona_name"`
		Wechat   string `xml:"legal_persona_wechat"`
		WXUser   string `xml:"wxuser"`
		TaskID   string `xml:"taskid"`
	} `xml:"info"`
}

func (n notice) subject() (DirectInput, error) {
	i := n.Info
	d := DirectInput{Kind: Enterprise, Name: i.Name, Code: i.Code, CodeType: i.CodeType, LegalPersonaName: i.Legal, LegalPersonaWechat: i.Wechat}
	if i.WXUser != "" && i.Code == "" {
		d = DirectInput{Kind: Personal, WXUser: i.WXUser}
	}
	err := d.normalize()
	return d, err
}

// Handle receives verified service-provider events only. The two methods share the InfoType,
// but neither the top-level AppId nor an unverified owner-supplied AppID identifies a workspace.
func (s *Service) Handle(ctx context.Context, m *callback.Message) error {
	if m.InfoType != NotifyRegistration || m.AppID != s.deps.Flow.ComponentAppID() {
		return nil
	}
	var n notice
	if err := xml.Unmarshal(m.Raw, &n); err != nil || n.Status == nil {
		return nil
	}
	d, err := n.subject()
	if err != nil {
		return nil
	}
	key := d.key()
	r := s.deps.Store
	row, err := scanAttempt(r.db.QueryRowContext(ctx, "SELECT "+attemptFields+" FROM mp_registration_attempt WHERE active_subject=?", key[:]))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.AppID != "" || m.CreateTime > 0 && m.CreateTime < row.CreatedAt.Unix() {
		return nil
	}
	stored, err := s.readData(ctx, row.ID)
	if err != nil {
		return err
	}
	if d.Kind == Enterprise && (d.Name != stored.Input.Name || d.LegalPersonaName != stored.Input.LegalPersonaName || !strings.EqualFold(d.LegalPersonaWechat, stored.Input.LegalPersonaWechat)) {
		return nil
	}
	task := n.TaskID
	if task == "" {
		task = n.Info.TaskID
	}
	if task != "" && stored.TaskID != "" && task != stored.TaskID {
		return nil
	}
	if task == "" || stored.TaskID == "" {
		// An old success, failure or manually closed application can arrive after a new submission.
		// Never use arrival order to assign that account to a different registration.
		var duplicate, ambiguous bool
		err = r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mp_registration_attempt WHERE registration_appid=? AND registration_appid<>''),
 EXISTS(SELECT 1 FROM mp_registration_attempt WHERE subject_hash=? AND id<>? AND (resolution IS NOT NULL OR status NOT IN ('failed','expired') OR checked_at IS NOT NULL))`, n.AppID, key[:], row.ID).Scan(&duplicate, &ambiguous)
		if err != nil || duplicate {
			return err
		}
		if ambiguous {
			return r.updateProgress(ctx, row.ID, row.Status, Unknown, "有相同资料的历史申请，需要平台核实本次结果", "", "微信")
		}
	}
	status, msg := noticeProgress(*n.Status)
	if status != Partial {
		return r.updateProgress(ctx, row.ID, row.Status, status, msg, "", "微信")
	}
	if !wechatAppID.MatchString(n.AppID) {
		return r.updateProgress(ctx, row.ID, row.Status, Unknown, "微信未返回可用的 AppID，请联系平台核实", "", "微信")
	}
	return s.acceptRegistration(ctx, row, n)
}

func (s *Service) acceptRegistration(ctx context.Context, row storedAttempt, n notice) error {
	r := s.deps.Store
	// Record creation before any one-shot exchange. Only the winning notification attempts it.
	res, err := r.db.ExecContext(ctx, `UPDATE mp_registration_attempt SET registration_appid=?,status='processing',recovery='authorize_existing',
 message='',verification='unverified',expires_at=NOW(6)+INTERVAL 60 SECOND,updated_at=NOW(6),events=JSON_ARRAY_APPEND(COALESCE(events,JSON_ARRAY()),'$',CAST(? AS JSON))
 WHERE id=? AND active_subject IS NOT NULL AND registration_appid='' AND resolution IS NULL`, n.AppID, eventJSON("微信", "注册成功"), row.ID)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil || changed != 1 {
		return err
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 35*time.Second)
	defer cancel()
	// A normal authorized event may already have saved the credential before this callback.
	exchanged := false
	if n.Code != "" {
		app, exchangeErr := s.deps.Flow.ExchangeExpected(work, n.Code, n.AppID)
		exchanged = exchangeErr == nil && app == n.AppID
	}
	if !exchanged {
		_, err = r.db.ExecContext(work, `UPDATE mp_registration_attempt SET status='partial',updated_at=NOW(6)
		WHERE id=? AND registration_appid=? AND status='processing' AND recovery='authorize_existing'`, row.ID, n.AppID)
		if err != nil {
			return err
		}
		return s.RecoverAuthorized(work, n.AppID)
	}
	row.AppID = n.AppID
	return s.bindDirect(work, row)
}

// RecoverAuthorized handles ordinary authorization arriving after registration.
// A platform-supplied AppID, old credential or previously unbound account cannot initiate a claim.
func (s *Service) RecoverAuthorized(ctx context.Context, appID string) error {
	if appID == "" {
		return nil
	}
	row, err := scanAttempt(s.deps.Store.db.QueryRowContext(ctx, `SELECT `+attemptFields+` FROM mp_registration_attempt
	WHERE registration_appid=? AND kind<>'official' AND resolution IS NULL AND recovery='authorize_existing'
	AND (status='partial' OR (status='processing' AND expires_at<=NOW(6)))
	AND EXISTS (SELECT 1 FROM authorizer_token t JOIN authorizer a ON a.appid=t.authorizer_appid
	WHERE t.authorizer_appid=registration_appid AND t.refresh_token<>'' AND a.auth_status=1 AND a.account_type=2
	AND a.authorized_at>=mp_registration_attempt.created_at AND a.unauthorized_at IS NULL AND a.tenant_id IS NULL)`, appID))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.bindDirect(ctx, row)
}

func (s *Service) bindDirect(work context.Context, row storedAttempt) error {
	r := s.deps.Store
	if row.actorVersion == nil {
		return ErrNotReady
	}
	res, err := r.db.ExecContext(work, `UPDATE mp_registration_attempt SET recovery='contact_platform'
	WHERE id=? AND registration_appid=? AND recovery='authorize_existing' AND status IN ('partial','processing') AND resolution IS NULL`, row.ID, row.AppID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return err
	}
	actor := Actor{TenantID: row.tenantID, AccountID: row.accountID, SessionVersion: *row.actorVersion, Platform: row.platform}
	status, recovery, message := Partial, contactPlatform, "授权成功，归属待核对"
	scope := actor.scope("")
	scope.AttemptID = row.ID
	if _, err = s.deps.Claims.ClaimRegisteredMiniProgram(work, row.AppID, scope); err == nil {
		status, recovery, message = Succeeded, "", "已加入工作空间"
	}
	_, err = r.db.ExecContext(work, `UPDATE mp_registration_attempt SET status=?,recovery=?,updated_at=NOW(6),
 events=JSON_ARRAY_APPEND(COALESCE(events,JSON_ARRAY()),'$',CAST(? AS JSON)) WHERE id=? AND status IN ('partial','processing') AND registration_appid=?`,
		status, recovery, eventJSON("系统", message), row.ID, row.AppID)
	return err
}
