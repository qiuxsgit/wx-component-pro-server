//go:build integration

package mpfiling_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type authServiceFake struct {
	mpfiling.WeChat
	submit, query int
	status        int
	task          int
	order         *int64
	fail          string
	combined      string
	err           error
	onQuery       func()
}

func (f *authServiceFake) MPBasicInfo(_ context.Context, _ string) (*wxopen.MPBasicInfo, error) {
	var b wxopen.MPBasicInfo
	err := json.Unmarshal([]byte(`{"appid":"filing_race","principal_type":0,"principal_name":"测试主体","wx_verify_info":{"qualification_verify":false}}`), &b)
	return &b, err
}
func (f *authServiceFake) GetICPEntranceInfo(context.Context, string) (wxopen.FilingEntrance, error) {
	n := 1024
	return wxopen.FilingEntrance{Status: &n}, nil
}
func (f *authServiceFake) VerifyMiniProgram(_ context.Context, _ string, data wxopen.AuthData, refill bool) (wxopen.VerificationResult, error) {
	f.submit++
	if data.PayType != 2 || data.ThirdPartyPhone != "010-87654321" || refill != (data.TaskID == "original") {
		panic("merchant or task incorrect")
	}
	return wxopen.VerificationResult{TaskID: "original", AppID: "filing_race", AuthURL: "https://mp.weixin.qq.com/opaque"}, f.err
}
func (f *authServiceFake) QueryMiniProgramAuth(_ context.Context, _ string, id string) (wxopen.VerificationResult, error) {
	f.query++
	if f.onQuery != nil {
		f.onQuery()
	}
	return wxopen.VerificationResult{TaskID: id, AppID: "filing_race", ApplyStatus: &f.status, TaskStatus: &f.task, OrderID: f.order, FailReason: f.fail, RefillReason: "证件号码 123456789012345678 小明 甲市乙路 请更正"}, f.err
}

func authService(t *testing.T, r *mpfiling.Repository, s mpfiling.Scope, f *authServiceFake) (*mpfiling.Service, mpfiling.ActionInput) {
	t.Helper()
	svc := mpfiling.NewService(mpfiling.NewMaterialLibrary(r, nil), f, func(context.Context, string) (string, error) { return "mock", nil }, func(context.Context) (string, error) { return "010-87654321", nil })
	d, err := svc.SaveDraft(t.Context(), s, mpfiling.DraftInput{Kind: "auth", Step: 4, Form: wxopen.CombinedData{AuthData: wxopen.AuthData{AccountName: "测试账号", CustomerType: 15, AccountNameType: 1, ContactInfo: wxopen.AuthContact{Name: "小明", Email: "mock@example.com", Mobile: "13000000000"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return svc, mpfiling.ActionInput{ID: d.ID, Revision: d.Revision, Action: "submit"}
}

func TestFilingServiceUnknown(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
	f := &authServiceFake{err: context.DeadlineExceeded}
	svc, in := authService(t, r, s, f)
	ctx := t.Context()
	if _, err := svc.Action(ctx, s, in); !errors.Is(err, mpfiling.ErrUnknown) {
		t.Fatal(err)
	}
	o, err := svc.Refresh(ctx, s)
	if err != nil || o.Current == nil || o.Current.State != "unknown" || len(o.Actions) != 0 {
		t.Fatal(err, o.Current)
	}
	in.Revision = o.Current.Revision
	if _, err = svc.Action(ctx, s, in); !errors.Is(err, mpfiling.ErrConflict) || f.submit != 1 {
		t.Fatal("double submit", err)
	}
	in.Action, in.Confirm, in.Evidence = "resolve", true, "not_received"
	if _, err = svc.Action(ctx, s, in); err == nil {
		t.Fatal("tenant closed unknown")
	}
	testdb.Exec(t, db, "INSERT INTO admin_user(id,username,password_hash,created_at,updated_at) VALUES (?,'filing_admin','x',NOW(6),NOW(6))", s.Actor)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", s.Actor) })
	admin, err := svc.ScopeFor(ctx, mpfiling.Scope{Actor: s.Actor, AppID: s.AppID, Platform: true, UpdatedBy: "平台"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.Action(ctx, admin, in)
	if err != nil || p.State != "closed" || p.Reason == "" {
		t.Fatal(err, p)
	}
	o, err = svc.Refresh(ctx, s)
	if err != nil || o.Current != nil || len(o.History) != 1 || o.History[0].UpdatedBy != "平台" {
		t.Fatal(err, o.History)
	}
}

func TestFilingServiceCallbacks(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
	f := &authServiceFake{status: 3}
	svc, in := authService(t, r, s, f)
	ctx := t.Context()
	p, err := svc.Action(ctx, s, in)
	if err != nil || p.AuthURL == "" || p.State != "authorizing" {
		t.Fatal(err, p.State)
	}
	id, _ := strconv.ParseInt(p.ID, 10, 64)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[156]' WHERE appid=?", s.AppID)
	inactive, err := svc.Application(ctx, s, id)
	if err != nil || inactive.AuthURL != "" {
		t.Fatal("link after withdrawal", err)
	}
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
	notice := func(task string) error {
		return svc.Handle(ctx, &callback.Message{InfoType: "notify_3rd_wxa_auth", Raw: []byte("<xml><appid>filing_race</appid><taskid>" + task + "</taskid><apply_status>4</apply_status></xml>")})
	}
	if err = notice("unrelated"); err == nil || f.query != 0 {
		t.Fatal("wrong task")
	}
	if err = notice("original"); err != nil {
		t.Fatal(err)
	}
	p, err = svc.Application(ctx, s, id)
	if err != nil || p.State != "refill" || len(p.Hints) != 1 || strings.Contains(p.Hints[0].Error, "12345678") {
		t.Fatal("refill or unmasked reason", err)
	}
	if err = notice("original"); err != nil {
		t.Fatal(err)
	}
	p2, err := svc.Application(ctx, s, id)
	if err != nil || p2.Revision != p.Revision {
		t.Fatal("duplicate changed revision", err)
	}
	in.Action, in.Revision = "refill", p.Revision
	if p, err = svc.Action(ctx, s, in); err != nil || p.State != "auth_review" || p.AuthURL != "" || f.submit != 2 {
		t.Fatal(err, p.State)
	}
	f.status = 4
	f.onQuery = func() {
		testdb.Exec(t, db, "UPDATE authorizer SET tenant_bound_at=DATE_ADD(tenant_bound_at,INTERVAL 1 SECOND) WHERE appid=?", s.AppID)
	}
	if err = notice("original"); err == nil {
		t.Fatal("late response applied after rebind")
	}
	if _, err = svc.Application(ctx, s, id); !errors.Is(err, mpfiling.ErrScope) {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE authorizer SET tenant_bound_at=DATE_SUB(tenant_bound_at,INTERVAL 1 SECOND) WHERE appid=?", s.AppID)
	f.onQuery = nil
	if err = notice("original"); err != nil {
		t.Fatal(err)
	}
	f.status = 3
	if err = notice("original"); err == nil {
		t.Fatal("terminal replay")
	}
	p, err = svc.Application(ctx, s, id)
	if err != nil || p.State != "passed" || p.Draft != nil || p.AuthURL != "" {
		t.Fatal(err, p)
	}
}

func TestFilingServiceAbandoned(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
	f := &authServiceFake{}
	svc, in := authService(t, r, s, f)
	ctx := t.Context()
	id, _ := strconv.ParseInt(in.ID, 10, 64)
	if err := svc.BeginSubmit(ctx, s, id, in.Revision); err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE mp_filing_application SET updated_at=DATE_SUB(NOW(6),INTERVAL 30 MINUTE) WHERE id=?", id)
	o, err := svc.Refresh(ctx, s)
	if err != nil || o.Current == nil || o.Current.State != "unknown" || len(o.Actions) > 0 || len(o.Current.Actions) > 0 || f.submit != 0 {
		t.Fatal(err, o.Current)
	}
}

func TestFilingDeleteReplacedContact(t *testing.T) {
	for _, mode := range []string{"edit", "reuse"} {
		t.Run(mode, func(t *testing.T) {
			db, r, s := filingDB(t)
			testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
			ctx := t.Context()
			f := &authServiceFake{status: 3}
			svc, in := authService(t, r, s, f)
			if _, err := svc.Action(ctx, s, in); err != nil {
				t.Fatal(err)
			}
			o, err := svc.Refresh(ctx, s)
			if err != nil || o.Current == nil || o.Current.State != "refill" || o.Current.Draft == nil || len(o.Current.Hints) != 1 || !strings.Contains(o.Current.Hints[0].Error, "请更正") {
				t.Fatal("missing original refill advice", err)
			}
			d := o.Current.Draft
			old, err := strconv.ParseInt(d.Refs["contact"], 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			workspace := s
			workspace.AppID, workspace.Ownership = "", ""
			next := mpfiling.DraftInput{Kind: d.Kind, Step: d.Step, ID: d.ID, Revision: d.Revision, Form: d.Form}
			contact := wxopen.AuthContact{Name: "小红", Mobile: "13800000001", Email: "new@example.org"}
			if mode == "reuse" {
				material := mpfiling.MaterialInput{Slot: "contact"}
				material.Form.AuthData.ContactInfo = contact
				m, err := svc.AddMaterial(ctx, workspace, material)
				if err != nil {
					t.Fatal(err)
				}
				next.Reuse = map[string]string{"contact": m.ID}
			} else {
				next.Form.AuthData.ContactInfo = contact
			}
			saved, err := svc.SaveDraft(ctx, s, next)
			if err != nil || saved.Refs["contact"] == "" || saved.Refs["contact"] == d.Refs["contact"] || saved.Form.AuthData.ContactInfo.Name != contact.Name {
				t.Fatal("replacement was not bound", err)
			}
			box, err := secretbox.New(strings.Repeat("ab", 32))
			if err != nil {
				t.Fatal(err)
			}
			checkSnapshot := func() {
				t.Helper()
				var encrypted string
				if err := db.QueryRow("SELECT snapshot_enc FROM mp_filing_application WHERE id=?", d.ID).Scan(&encrypted); err != nil {
					t.Fatal(err)
				}
				raw, err := box.Open(encrypted)
				if err != nil || !strings.Contains(raw, contact.Name) || strings.Contains(raw, "小明") || strings.Contains(raw, "乙路") {
					t.Error("snapshot retained obsolete details", err)
				}
			}
			checkSnapshot()
			if err := svc.DeleteMaterial(ctx, workspace, old); err != nil {
				t.Fatal(err)
			}
			queries := f.query
			o, err = svc.Refresh(ctx, s)
			if err != nil || f.query <= queries || o.Current == nil || len(o.Current.Hints) != 1 || o.Current.Hints[0].KeyName != "认证" || strings.Contains(o.Current.Hints[0].Error, "小明") || strings.Contains(o.Current.Hints[0].Error, "乙路") {
				t.Error("re-query restored obsolete contact in refill hint", err)
			}
			checkSnapshot()
		})
	}
}

func TestFilingDeleteDuringNotice(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
	f := &authServiceFake{status: 3}
	svc, in := authService(t, r, s, f)
	ctx := t.Context()
	draft, err := svc.GetDraft(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	id, err := strconv.ParseInt(draft.Refs["contact"], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Action(ctx, s, in); err != nil {
		t.Fatal(err)
	}
	f.onQuery = func() {
		scope := s
		scope.AppID, scope.Ownership = "", ""
		if err = svc.DeleteMaterial(ctx, scope, id); err != nil {
			t.Fatal(err)
		}
	}
	m := &callback.Message{InfoType: "notify_3rd_wxa_auth", Raw: []byte("<xml><appid>filing_race</appid><taskid>original</taskid></xml>")}
	if err = svc.Handle(ctx, m); err == nil {
		t.Fatal("stale result overwrote deletion")
	}
	f.onQuery = nil
	if err = svc.Handle(ctx, m); err != nil {
		t.Fatal(err)
	}
	draft, err = svc.GetDraft(ctx, s)
	if err != nil || draft.State != "refill" || draft.Refs["contact"] != "" || draft.Form.AuthData.ContactInfo.Name != "" {
		t.Fatal("contact recovered by callback", err)
	}
	applicationID, _ := strconv.ParseInt(in.ID, 10, 64)
	p, err := svc.Application(ctx, s, applicationID)
	if err != nil || len(p.Hints) != 1 || p.Hints[0].KeyName != "认证" || strings.Contains(p.Hints[0].Error, "小明") || strings.Contains(p.Hints[0].Error, "乙路") {
		t.Fatal("refill restored deleted contact", err)
	}
	f.status, f.fail = 5, "证件过期 小明 13000000000 甲市乙路"
	if err = svc.Handle(ctx, m); err != nil {
		t.Fatal(err)
	}
	o, err := svc.Refresh(ctx, s)
	if err != nil || o.Current != nil || len(o.History) != 1 {
		t.Fatal("missing terminal history", err)
	}
	if cause := o.History[0].Reason; !strings.Contains(cause, "证件过期") || strings.Contains(cause, "小明") || strings.Contains(cause, "乙路") || strings.Contains(cause, "13000") {
		t.Fatal("unsafe history after contact deletion")
	}
	var cleared bool
	if err = db.QueryRow("SELECT snapshot_enc IS NULL AND material_refs IS NULL FROM mp_filing_application WHERE id=?", in.ID).Scan(&cleared); err != nil || !cleared {
		t.Fatal("uncleared terminal snapshot", err)
	}
}

func (f *authServiceFake) CheckMPName(context.Context, string, string) (*wxopen.MPNameCheck, error) {
	hit := false
	return &wxopen.MPNameCheck{Hit: &hit}, nil
}
func (f *authServiceFake) QueryAuthAndICP(_ context.Context, _ string, procedure string) (wxopen.CombinedResult, error) {
	f.combined = procedure
	return wxopen.CombinedResult{ProcedureID: procedure, ProcedureStatus: &f.status}, nil
}

func TestFilingNoticeTaskIDOnly(t *testing.T) {
	db, r, s := filingDB(t)
	f := &authServiceFake{status: 22}
	svc, in := authService(t, r, s, f)
	testdb.Exec(t, db, "UPDATE mp_filing_application SET kind='combined',state='auth_review',procedure_id='original' WHERE id=?", in.ID)
	m := &callback.Message{InfoType: "notify_3rd_wxa_auth_and_icp", Raw: []byte("<xml><appid>filing_race</appid><procedure_status>19</procedure_status><taskid>different</taskid></xml>")}
	if err := svc.Handle(t.Context(), m); err != nil || f.combined != "original" {
		t.Fatal(err, f.combined)
	}
	id, _ := strconv.ParseInt(in.ID, 10, 64)
	p, err := svc.Application(t.Context(), s, id)
	if err != nil || p.State != "icp_review" {
		t.Fatal(err, p.State)
	}
}

func TestFilingNamePermission(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30]' WHERE appid=?", s.AppID)
	f := &authServiceFake{}
	svc, in := authService(t, r, s, f)
	ctx := t.Context()
	o, err := svc.Refresh(ctx, s)
	if err != nil || !strings.Contains(o.Blocked["auth"], "31") || !strings.Contains(o.Blocked["combined"], "31") {
		t.Error("missing permission hint", err)
	}
	if _, err = svc.Action(ctx, s, in); err == nil || !strings.Contains(err.Error(), "31") || f.submit != 0 {
		t.Fatal("name check bypassed", err)
	}
}

func TestFilingAuthRefillAndFailure(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
	f := &authServiceFake{status: 3}
	svc, in := authService(t, r, s, f)
	ctx := t.Context()
	if _, err := svc.Action(ctx, s, in); err != nil {
		t.Fatal(err)
	}
	o, err := svc.Refresh(ctx, s)
	if err != nil || o.Current.State != "refill" {
		t.Fatal("expected refill", err)
	}
	in.Action, in.Revision = "refill", o.Current.Revision
	if _, err = svc.Action(ctx, s, in); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []int{3, 2} {
		f.status = stage
		o, err = svc.Refresh(ctx, s)
		if err != nil || o.Current.State != "auth_review" {
			t.Fatal("stale rejection", stage, err)
		}
	}
	f.status, f.fail = 5, "证件过期 小明 13000000000"
	o, err = svc.Refresh(ctx, s)
	if err != nil || o.Current != nil || len(o.History) != 1 || !strings.Contains(o.History[0].Reason, "证件过期") || strings.Contains(o.History[0].Reason, "小明") {
		t.Fatal("failure reason", err)
	}
}

func TestFilingPaymentClosure(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
	testdb.Exec(t, db, "INSERT INTO admin_user(id,username,password_hash,created_at,updated_at) VALUES (?,'filing_admin','x',NOW(6),NOW(6))", s.Actor)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", s.Actor) })
	ctx := t.Context()
	order := int64(123)
	f := &authServiceFake{order: &order, task: 15}
	svc, in := authService(t, r, s, f)
	admin, err := svc.ScopeFor(ctx, mpfiling.Scope{Actor: s.Actor, AppID: s.AppID, Platform: true, UpdatedBy: "平台"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Action(ctx, s, in); err != nil {
		t.Fatal(err)
	}
	o, err := svc.Refresh(ctx, admin)
	if err != nil || o.Current == nil || o.Current.State != "paying" {
		t.Fatal("expected paying", err)
	}
	f.task = 1
	o, err = svc.Refresh(ctx, admin)
	if err != nil || o.Current == nil || o.Current.State != "unknown" || len(o.Current.Actions) > 0 {
		t.Fatal("no protection", err)
	}
	in.Action, in.Revision, in.Evidence, in.Confirm = "resolve", o.Current.Revision, "closed_by_wechat", true
	if _, err = svc.Action(ctx, admin, in); !errors.Is(err, mpfiling.ErrConflict) {
		t.Fatal("payment protection bypass", err)
	}
	// 用测试密钥调整本地夹具的保护时钟，不触发额外微信写入。
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	var encrypted string
	if err = db.QueryRow("SELECT snapshot_enc FROM mp_filing_application WHERE id=?", in.ID).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	raw, err := box.Open(encrypted)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	var until time.Time
	if err = json.Unmarshal(fields["PaymentProtectedUntil"], &until); err != nil || time.Until(until) < 5*time.Hour+59*time.Minute || time.Until(until) > 6*time.Hour {
		t.Fatal("wrong protection clock", err)
	}
	fields["PaymentProtectedUntil"] = json.RawMessage(`"2000-01-01T00:00:00Z"`)
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err = box.Seal(string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "UPDATE mp_filing_application SET snapshot_enc=? WHERE id=?", encrypted, in.ID)
	o, err = svc.Refresh(ctx, admin)
	if err != nil || o.Current == nil {
		t.Fatal("payment closure unavailable", err)
	}
	options, err := json.Marshal(o.Current)
	if err != nil || !strings.Contains(string(options), `"resolve_evidence":["closed_by_wechat"]`) {
		t.Fatal("payment closure evidence", string(options), err)
	}
	f.err = context.DeadlineExceeded
	if _, err = svc.Action(ctx, admin, in); !errors.Is(err, mpfiling.ErrWeChat) {
		t.Fatal("closure without query", err)
	}
	f.err = nil
	in.Evidence = "not_received"
	if _, err = svc.Action(ctx, admin, in); !errors.Is(err, mpfiling.ErrConflict) {
		t.Fatal("wrong payment evidence", err)
	}
	in.Evidence = "closed_by_wechat"
	p, err := svc.Action(ctx, admin, in)
	if err != nil || p.State != "closed" || f.submit != 1 {
		t.Fatal("manual closure", err, p.State)
	}
}

func TestFilingPayTimeoutThenRefill(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30,31]' WHERE appid=?", s.AppID)
	order := int64(123)
	f := &authServiceFake{order: &order, task: 15}
	svc, in := authService(t, r, s, f)
	ctx := t.Context()
	if _, err := svc.Action(ctx, s, in); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		task, apply int
		state       string
	}{{15, 0, "paying"}, {1, 0, "unknown"}, {12, 3, "refill"}} {
		f.task, f.status = step.task, step.apply
		o, err := svc.Refresh(ctx, s)
		if err != nil || o.Current == nil || o.Current.State != step.state {
			t.Fatal("unexpected payment state", step, err)
		}
		in.Revision = o.Current.Revision
	}
	in.Action = "refill"
	p, err := svc.Action(ctx, s, in)
	if err != nil || p.State != "auth_review" || !p.Paid || p.AuthURL != "" || p.PayURL != "" || f.submit != 2 {
		t.Fatal("original order was not refilled", err, p.State)
	}
}

func (f *authServiceFake) ICPSubjectTypes(context.Context, string) ([]wxopen.FilingOption, error) {
	return []wxopen.FilingOption{{Type: 17, Name: "个体工商户"}}, f.err
}

func TestFilingCombinedSubjectReuse(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "INSERT INTO admin_user(id,username,password_hash,created_at,updated_at) VALUES (?,'filing_admin','x',NOW(6),NOW(6))", s.Actor)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", s.Actor) })
	ctx := t.Context()
	svc := mpfiling.NewService(mpfiling.NewMaterialLibrary(r, nil), &authServiceFake{}, func(context.Context, string) (string, error) { return "mock", nil }, nil)
	workspace := s
	workspace.AppID = ""
	subject := mpfiling.MaterialInput{Slot: "subject"}
	subject.Form.ICPSubject.BaseInfo = wxopen.FilingSubjectBase{Type: 17, Name: "个体店", Province: "10", City: "11", District: "12", Address: "测试地址"}
	subject.Form.ICPSubject.OrganizeInfo = wxopen.FilingOrganization{CertificateType: 8, CertificateNumber: "123456789", CertificateAddress: "注册地址"}
	m, err := svc.AddMaterial(ctx, workspace, subject)
	if err != nil {
		t.Fatal(err)
	}
	in := mpfiling.DraftInput{Kind: "combined", Step: 1, Reuse: map[string]string{"subject": m.ID}}
	in.Form.AuthData.CustomerType = 1
	d, err := svc.SaveDraft(ctx, s, in)
	if err != nil || d.Form.AuthData.CustomerType != 12 {
		t.Fatal("customer reused merchant as enterprise", d.Form.AuthData.CustomerType, err)
	}
	admin, err := svc.ScopeFor(ctx, mpfiling.Scope{Actor: s.Actor, AppID: s.AppID, Platform: true, UpdatedBy: "平台"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetDraft(ctx, admin)
	if err != nil || got.Form.AuthData.CustomerType != 12 || got.Form.ICPSubject.BaseInfo.Type != 17 || got.Refs["subject"] != m.ID {
		t.Fatal("platform did not resume merchant", err)
	}
}

func TestFilingOldVerificationNotice(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	svc, in := authService(t, r, s, &authServiceFake{})
	testdb.Exec(t, db, "UPDATE mp_filing_application SET kind='combined',state='preparing',verify_task_id='old' WHERE id=?", in.ID)
	d, err := r.GetDraft(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	d.Form.AuthData.ContactInfo.Mobile = "13900000000"
	d, err = r.SaveDraft(ctx, s, mpfiling.DraftInput{Kind: d.Kind, Step: d.Step, ID: d.ID, Revision: d.Revision, Form: d.Form})
	if err != nil {
		t.Fatal(err)
	}
	m := &callback.Message{InfoType: "notify_icpfiling_verify_result", Raw: []byte("<xml><verify_appid>filing_race</verify_appid><task_id>old</task_id></xml>")}
	if err = svc.Handle(ctx, m); err == nil || !strings.Contains(err.Error(), "核身任务不匹配") {
		t.Fatal("old notification matched", err)
	}
	id, _ := strconv.ParseInt(d.ID, 10, 64)
	p, err := svc.Application(ctx, s, id)
	if err != nil || p.Revision != d.Revision || p.Verification != "" {
		t.Fatal("old notification changed verification", err)
	}
}
