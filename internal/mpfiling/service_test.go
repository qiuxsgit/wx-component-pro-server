package mpfiling

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func num(v int) *int { return &v }

type combinedClient struct {
	WeChat
	calls int
	err   error
}

func (c *combinedClient) SubmitAuthAndICP(_ context.Context, _ string, d wxopen.CombinedData) (wxopen.CombinedResult, error) {
	c.calls++
	if d.AuthData.TaskID != "original" || d.AuthData.PayType != 2 {
		panic("missing merchant payment or original task")
	}
	return wxopen.CombinedResult{ProcedureID: "original", PayURL: "https://mp.weixin.qq.com/"}, c.err
}

func TestCombinedRefill(t *testing.T) {
	a := application{Kind: "combined", State: "auth_review", ProcedureID: "original"}
	a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(19)})
	a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(23)})
	terminal, err := a.prepareSave(Scope{})
	if err != nil || terminal || !a.AuthPassed || a.State != "refill" || !a.Paid {
		t.Fatal(a.State, err)
	}
	client := new(combinedClient)
	svc := Service{wx: client}
	if err := svc.submit(t.Context(), "token", "wx", &a, a.Form, true); err != nil || client.calls != 1 || a.PayURL != "" || a.State != "icp_review" {
		t.Fatal(err, client.calls, a.State)
	}
	a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(15)})
	if a.State != "icp_review" {
		t.Fatal("repeated payment")
	}
}

func TestUnknownSubmit(t *testing.T) {
	client := &combinedClient{err: context.DeadlineExceeded}
	a := application{Kind: "combined", ProcedureID: "original", State: "refill"}
	svc := Service{wx: client}
	if err := svc.submit(t.Context(), "token", "wx", &a, a.Form, true); !errors.Is(err, ErrUnknown) || a.State != "unknown" || a.editable() {
		t.Fatal(err, a.State)
	}
	a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(18)})
	if a.State != "unknown" || client.calls != 1 {
		t.Fatal("stale rejection unlocked uncertain order")
	}
	if a.resolve(Scope{}, ActionInput{Confirm: true, Evidence: "not_received"}) == nil {
		t.Fatal("non-admin recovery")
	}
}

func TestFilingTransitions(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		kind     string
		hours    int
		verified bool
		want     string
	}{
		{"combined", 23, true, "verified"}, {"combined", 24, true, "expired"}, {"icp", 24, false, "expired"}, {"icp", 24, true, "verified"}, {"icp", 72, true, "expired"},
	} {
		a := application{Kind: tc.kind, VerifyTaskID: "task"}
		a.VerifyAt = now.Add(-time.Duration(tc.hours) * time.Hour)
		if tc.verified {
			a.VerifiedTask = "task"
		}
		if got := a.verification(now); got != tc.want {
			t.Fatal(tc, got)
		}
	}
	for _, tc := range []struct {
		task, apply int
		want        string
	}{{0, 0, "authorizing"}, {1, 0, "failed"}, {2, 0, "failed"}, {12, 3, "refill"}, {12, 5, "failed"}, {15, 0, "paying"}, {12, 1, "paying"}, {12, 4, "passed"}} {
		a := application{Kind: "annual", State: "authorizing", TaskID: "old"}
		a.authResult(wxopen.VerificationResult{TaskStatus: num(tc.task), ApplyStatus: num(tc.apply)})
		if a.State != tc.want {
			t.Fatal(tc, a.State)
		}
	}
	a := application{Kind: "icp", State: "icp_review"}
	a.icpResult(wxopen.FilingEntrance{Status: num(4), FilingAudit: wxopen.FilingAudit{SMSVerifyStatus: num(1)}})
	if a.State != "bureau_review" || a.SMSStatus != 1 {
		t.Fatal(a.State)
	}
	a.Media = map[string]string{"license": "x"}
	if !errors.Is(a.reject(&wxopen.APIError{ErrCode: 40007}, nil), ErrRejected) {
		t.Fatal("expected media rejection")
	}
	if len(a.Media) != 0 {
		t.Fatal("expired media retained")
	}
}

func TestProgressPrivate(t *testing.T) {
	a := application{Kind: "combined", State: "paying"}
	a.PayURL = "https://mp.weixin.qq.com/pay/opaque"
	a.SubmittedAt = time.Now()
	if a.progress(Scope{}).PayURL != "" || a.progress(Scope{Manage: true}).PayURL == "" {
		t.Fatal("wrong payment visibility")
	}
	a.SubmittedAt = time.Now().Add(-25 * time.Hour)
	if a.progress(Scope{Manage: true}).PayURL != "" || a.State != "paying" {
		t.Fatal("expired link or local unlock")
	}
}

func TestFilingPaidRecovery(t *testing.T) {
	a := application{Kind: "combined", ProcedureID: "original", State: "unknown"}
	a.Paid, a.AuthPassed = true, true
	admin := Scope{Platform: true}
	if a.resolve(admin, ActionInput{Confirm: true, Evidence: "closed_by_wechat"}) == nil {
		t.Fatal("force close")
	}
	if err := a.resolve(admin, ActionInput{Confirm: true, Evidence: "not_received"}); err != nil || a.State != "refill" || !a.AuthPassed || a.ProcedureID != "original" {
		t.Fatal("lost original paid task", err)
	}
}

type filingOptions struct{ WeChat }

func (filingOptions) CheckMPName(context.Context, string, string) (*wxopen.MPNameCheck, error) {
	hit := false
	return &wxopen.MPNameCheck{Hit: &hit}, nil
}

func (filingOptions) ICPSubjectTypes(context.Context, string) ([]wxopen.FilingOption, error) {
	return []wxopen.FilingOption{{Type: 5, Name: "个人"}, {Type: 4, Name: "企业"}, {Type: 17, Name: "个体工商户"}}, nil
}
func (filingOptions) ICPCertificateTypes(context.Context, string) ([]wxopen.FilingOption, error) {
	return []wxopen.FilingOption{{Type: 2, SubjectType: num(5)}, {Type: 1, SubjectType: num(4)}, {Type: 8, SubjectType: num(17)}}, nil
}
func (filingOptions) ICPDistricts(context.Context, string) ([]wxopen.FilingDistrict, error) {
	return []wxopen.FilingDistrict{{Code: 10, SubList: []wxopen.FilingDistrict{{Code: 11, SubList: []wxopen.FilingDistrict{{Code: 12}}}}}}, nil
}
func (filingOptions) ICPServiceContentTypes(context.Context, string) ([]wxopen.FilingOption, error) {
	return []wxopen.FilingOption{{Type: 2, ParentType: num(1)}}, nil
}
func (filingOptions) ICPApprovalTypes(context.Context, string) ([]wxopen.FilingOption, error) {
	return []wxopen.FilingOption{{Type: 7, Name: "新闻"}, {Type: 24, Name: "以上都不涉及"}}, nil
}

func TestFilingMediaAndValidation(t *testing.T) {
	svc := Service{wx: filingOptions{}}
	a := application{Kind: "combined", State: "preparing", Refs: map[string]string{}}
	a.Media = map[string]string{}
	for _, slot := range []string{"license", "subject_front", "subject_back", "applet_front", "applet_back", "approval:0", "promise_video", "qualification_other:0", "holding_photo"} {
		a.Refs[slot] = "1"
		a.Media[slot] = "media-" + slot
	}
	a.Form.AuthData = wxopen.AuthData{ContactInfo: wxopen.AuthContact{Name: "小明", Email: "test@example.org"}, AccountName: "测试", AccountNameType: 1, CustomerType: 1}
	a.Form.ICPSubject.BaseInfo = wxopen.FilingSubjectBase{Type: 4, Name: "测试主体", Province: "10", City: "11", District: "12", Address: "测试地址"}
	a.Form.ICPSubject.OrganizeInfo = wxopen.FilingOrganization{CertificateType: 1, CertificateNumber: "org", CertificateAddress: "注册地址"}
	person := wxopen.FilingPrincipal{Name: "小明", Email: "test@example.org", Mobile: "13012345678", EmergencyContact: "13000000000", CertificateType: 2, CertificateNumber: "person", CertificateValidityDateStart: "20200101", CertificateValidityDateEnd: "长期"}
	a.Form.ICPSubject.PrincipalInfo = person
	a.Form.ICPApplets.PrincipalInfo = person
	a.Form.ICPApplets.BaseInfo = wxopen.FilingAppletBase{ServiceContentTypes: []int{2}, Comment: "这是测试用的经营和服务内容说明字段不含个人资料", NRLXDetails: []wxopen.FilingApproval{{Type: 7, Code: "新闻审批"}}}
	v := AccountStatus{Subject: "测试主体", PrincipalType: num(1)}
	ctx := t.Context()
	if err := svc.validate(ctx, a, permissions{name: true}, v, "mock"); err != nil {
		t.Fatal(err)
	}
	merchant := a
	merchant.Form.ICPSubject.BaseInfo.Type = 17
	merchant.Form.ICPSubject.OrganizeInfo.CertificateType = 8
	if err := svc.validate(ctx, merchant, permissions{name: true}, v, "mock"); !errors.Is(err, ErrInvalidDraft) {
		t.Fatal("individual merchant accepted as enterprise", err)
	}
	merchant.Form.AuthData.CustomerType = 12
	if err := svc.validate(ctx, merchant, permissions{name: true}, v, "mock"); err != nil {
		t.Fatal("individual merchant rejected", err)
	}
	d, err := svc.materials(ctx, Scope{}, &a, "mock")
	if err != nil || d.AuthData.Qualification != d.ICPSubject.OrganizeInfo.CertificatePhoto || d.ICPApplets.BaseInfo.NRLXDetails[0].Media != "media-approval:0" || a.Form.ICPApplets.BaseInfo.NRLXDetails[0].Media != "" || d.ICPMaterials.PromiseVideo[0] != "media-promise_video" {
		t.Fatal("attachment mismatch", err)
	}
	if m := mediaField("applet_back", &d); m.CertificateType == nil || *m.CertificateType != 2 || m.OrderField != "icp_applets.principal_info.certificate_photo_back" {
		t.Fatal(m)
	}
	if mediaField("promise_video", &d).Type != "video" {
		t.Fatal("not video")
	}
	delete(a.Refs, "approval:0")
	if err = svc.validate(ctx, a, permissions{name: true}, v, "mock"); !errors.Is(err, ErrInvalidDraft) {
		t.Fatal("missing approval")
	}
	a.Form.ICPApplets.BaseInfo.NRLXDetails = []wxopen.FilingApproval{{Type: 24}}
	a.Kind = "icp"
	if err = svc.validate(ctx, a, permissions{name: true}, v, "mock"); err != nil {
		t.Fatal(err)
	}
	a.Form.ICPSubject.BaseInfo.Name = "其他主体"
	if err = svc.validate(ctx, a, permissions{name: true}, v, "mock"); !errors.Is(err, ErrInvalidDraft) {
		t.Fatal("wrong subject")
	}
}

func TestFilingFaceAndSMS(t *testing.T) {
	a := application{Kind: "combined", VerifyTaskID: "v1"}
	finish := true
	task := wxopen.FilingVerifyTask{IsFinish: &finish, FaceStatus: num(3)}
	a.verifyResult(task)
	if a.VerifiedTask != "" {
		t.Fatal("missing sms")
	}
	task.AlongWithAuthResult = num(9)
	a.verifyResult(task)
	if a.VerifiedTask != "v1" {
		t.Fatal("missing face")
	}
	a.clearVerification()
	a.AuthPassed = true
	a.VerifyTaskID = "v2"
	task.AlongWithAuthResult = nil
	a.verifyResult(task)
	if a.VerifiedTask != "v2" {
		t.Fatal("unnecessary second sms")
	}
}

func TestFilingAnnualEligibility(t *testing.T) {
	v := AccountStatus{PrincipalType: num(0), phone: "010-12345678"}
	annual, verified := true, true
	v.Annual, v.Verified = &annual, &verified
	p := permissions{auth: true, profile: true, name: true}
	if v.blocked(p, "annual", false, false) != "" || v.blocked(p, "combined", false, false) == "" {
		t.Fatal("annual eligibility")
	}
	annual = false
	if v.blocked(p, "annual", false, false) == "" {
		t.Fatal("annual outside window")
	}
}

type releaseClient struct {
	WeChat
	verified bool
	queries  int
	released int64
	err      error
}

func (c *releaseClient) MPBasicInfo(context.Context, string) (*wxopen.MPBasicInfo, error) {
	var b wxopen.MPBasicInfo
	if err := json.Unmarshal([]byte(`{"appid":"wx","principal_type":0,"principal_name":"测试主体","wx_verify_info":{"qualification_verify":true,"annual_review":true}}`), &b); err != nil {
		return nil, err
	}
	b.Verify.Qualification = &c.verified
	return &b, nil
}
func (c *releaseClient) GetICPEntranceInfo(context.Context, string) (wxopen.FilingEntrance, error) {
	return wxopen.FilingEntrance{Status: num(1024), Available: num(1)}, nil
}
func (c *releaseClient) GetMPReleaseTime(context.Context, string) (int64, error) {
	c.queries++
	return c.released, c.err
}

func TestFilingRenameEligibility(t *testing.T) {
	c := &releaseClient{verified: true, released: 1640763902}
	svc := Service{wx: c, phone: func(context.Context) (string, error) { return "010-87654321", nil }}
	p := permissions{auth: true, icp: true, profile: true, name: true}
	status := func(checkRename bool) AccountStatus {
		return svc.account(t.Context(), Scope{AppID: "wx"}, p, "mock", checkRename)
	}
	if got := status(true).blocked(p, "auth", false, false); got != "" {
		t.Fatal("external release not recognized", got)
	}
	c.released = 0
	if got := status(true).blocked(p, "auth", false, false); got == "" {
		t.Fatal("unreleased rename")
	}
	c.err = errors.New("offline")
	v := status(true)
	if v.blocked(p, "auth", false, false) != "暂无法核实微信线上版本，请刷新后重试" || v.blocked(p, "annual", false, false) != "" || v.blocked(p, "icp", false, false) != "" || v.blocked(p, "auth", true, false) != "" {
		t.Fatal("release query failure leaked to other actions")
	}
	status(false)
	c.verified = false
	if status(true).blocked(p, "auth", false, false) != "" {
		t.Fatal("first time must not require release")
	}
	c.verified = true
	p.auth = false
	status(true)
	if c.queries != 3 {
		t.Fatal("unnecessary release query", c.queries)
	}
}

func TestFilingResubmittedReview(t *testing.T) {
	for _, tc := range []struct {
		reject, review, follow int
		want                   string
	}{{23, 22, 24, "bureau_review"}, {18, 17, 19, "auth_passed"}} {
		a := application{Kind: "combined", State: "auth_review", ProcedureID: "original"}
		a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(tc.reject)})
		svc := Service{wx: new(combinedClient)}
		if err := svc.submit(t.Context(), "token", "wx", &a, a.Form, true); err != nil {
			t.Fatal(err)
		}
		a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(tc.reject)})
		if a.editable() {
			t.Errorf("stale rejection %d reopened refill", tc.reject)
		}
		a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(tc.review)})
		a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(tc.follow)})
		if a.State != tc.want {
			t.Errorf("stuck in %s", a.State)
		}
	}
}

func TestFilingPayTimeout(t *testing.T) {
	for _, id := range []string{"", "123"} {
		a := application{Kind: "auth", State: "paying", TaskID: "x", OrderID: id}
		a.authResult(wxopen.VerificationResult{TaskStatus: num(1), ApplyStatus: num(0)})
		admin := Scope{Platform: true, Manage: true}
		if a.State != "unknown" || a.editable() || len(a.progress(admin).Actions) != 0 {
			t.Errorf("timeout unlocked payment %q %s", id, a.State)
		}
		if a.resolve(admin, ActionInput{Confirm: true, Evidence: "closed_by_wechat"}) == nil {
			t.Fatal("premature release")
		}
		a.authResult(wxopen.VerificationResult{TaskStatus: num(12), ApplyStatus: num(2)})
		if a.State != "auth_review" || !a.Paid {
			t.Fatal("late payment", a.State)
		}
	}
}

func TestFilingFailureHistory(t *testing.T) {
	for _, kind := range []string{"auth", "combined"} {
		a := application{Kind: kind, State: "auth_review"}
		a.Form.AuthData.ContactInfo.Name = "小明"
		reason := "证件过期 小明 13000000000 https://example.org/private"
		if kind == "auth" {
			a.authResult(wxopen.VerificationResult{ApplyStatus: num(5), FailReason: reason})
		} else {
			a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(20), FailReason: reason})
		}
		terminal, err := a.prepareSave(Scope{})
		if err != nil || !terminal || !strings.Contains(a.Reason, "证件过期") || strings.Contains(a.Reason, "1300") || strings.Contains(a.Reason, "小明") || strings.Contains(a.Reason, "private") {
			t.Fatal("unsafe or missing failure reason", kind)
		}
	}
}

func TestFilingRepeatedRejection(t *testing.T) {
	a := application{Kind: "combined", State: "icp_review"}
	a.Refilled, a.CheckRejection, a.Paid, a.AuthPassed = true, true, true, true
	for _, tc := range []struct {
		n     int
		state string
	}{{23, "icp_review"}, {23, "refill"}, {22, "icp_review"}, {23, "refill"}} {
		a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(tc.n)})
		if a.State != tc.state {
			t.Fatal(tc, a.State)
		}
	}
	v := AccountStatus{Subject: "测试", PrincipalType: num(1), Status: num(3), Available: num(1), phone: "010-12345678"}
	p := permissions{auth: true, icp: true, profile: true}
	if v.blocked(p, "combined", true, true) != "" || v.blocked(p, "icp", true, false) != "" || v.blocked(p, "combined", true, false) != namePermission {
		t.Fatal("wrong name permission for refill")
	}
}

func TestFilingDelayedPaymentRefill(t *testing.T) {
	a := application{Kind: "auth", TaskID: "original", State: "paying", OrderID: "123"}
	a.authResult(wxopen.VerificationResult{TaskStatus: num(1), ApplyStatus: num(0)})
	a.authResult(wxopen.VerificationResult{TaskStatus: num(12), ApplyStatus: num(3), RefillReason: "证件过期"})
	if a.State != "refill" || !a.Paid || a.TaskID != "original" || !a.PaymentProtectedUntil.IsZero() {
		t.Fatal("delayed payment did not restore rejected order", a.State)
	}
	a.State = "unknown"
	a.authResult(wxopen.VerificationResult{TaskStatus: num(12), ApplyStatus: num(3)})
	if a.State != "unknown" {
		t.Fatal("uncertain refill unlocked")
	}
}

func TestFilingDeletedIdentityFailure(t *testing.T) {
	for _, kind := range []string{"auth", "combined"} {
		a := application{Kind: kind, State: "auth_review"}
		a.Form.AuthData.ContactInfo.Name = "小明"
		a.removeSlot("contact")
		for _, detail := range []string{"证件过期 小明 13000000000 甲市乙路", "小明 甲市乙路 无法确认"} {
			if kind == "auth" {
				a.authResult(wxopen.VerificationResult{ApplyStatus: num(5), FailReason: detail})
			} else {
				a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(20), FailReason: detail})
			}
			reason := a.Reason
			a.State = "auth_review"
			if strings.Contains(reason, "小明") || strings.Contains(reason, "乙路") || strings.Contains(reason, "13000") || strings.Contains(detail, "证件过期") && !strings.Contains(reason, "证件过期") {
				t.Fatal("leaked deleted contact or lost safe summary")
			}
		}
	}
}

func TestFilingResolveEvidence(t *testing.T) {
	admin := Scope{Platform: true, Manage: true}
	a := application{Kind: "icp", State: "unknown"}
	a.SubmittedAt = time.Now().Add(-time.Hour)
	raw, err := json.Marshal(a.progress(admin))
	if err != nil || !strings.Contains(string(raw), `"resolve_evidence":["not_received"]`) {
		t.Fatal("refill recovery should allow not_received only", string(raw), err)
	}
	if err := a.resolve(admin, ActionInput{Confirm: true, Evidence: "closed_by_wechat"}); !errors.Is(err, ErrConflict) {
		t.Fatal("accepted wrong evidence", err)
	}
	p := a.progress(Scope{Manage: true})
	raw, err = json.Marshal(p)
	if err != nil || strings.Contains(string(raw), "resolve") {
		t.Fatal("customer can see platform recovery", err)
	}
}

func TestFilingDeletedIdentityRefill(t *testing.T) {
	a := application{Kind: "combined", State: "icp_review", Refs: map[string]string{"subject": "1"}}
	a.Form.ICPSubject.BaseInfo.Address = "甲市乙路"
	a.Hints = []wxopen.FilingAuditField{{KeyName: "主体地址", Error: "甲市乙路地址不正确"}}
	a.removeSlot("subject")
	if len(a.Hints) != 1 || strings.Contains(a.Hints[0].Error, "乙路") {
		t.Fatal("existing hint retained a deleted address")
	}
	for _, key := range []string{"主体地址", "icp_subject.principal_info.name", "小明 甲市乙路"} {
		hint := wxopen.FilingAuditField{KeyName: key, Error: "甲市乙路地址不正确", Suggest: "联系小明"}
		a.combinedResult(wxopen.CombinedResult{ProcedureStatus: num(23), ICPAudit: &wxopen.FilingAudit{AuditData: []wxopen.FilingAuditField{hint, hint}}})
		a.redactHints()
		if len(a.Hints) != 1 {
			t.Fatal("missing controlled hint")
		}
		h := a.Hints[0]
		if strings.Contains(h.KeyName, "小明") || strings.Contains(h.Error, "乙路") || strings.Contains(h.Suggest, "小明") || h.Error == "" || (key == "主体地址" && !strings.Contains(h.KeyName, "主体")) || (key == "icp_subject.principal_info.name" && !strings.Contains(h.KeyName, "负责人")) {
			t.Fatal("unsafe or missing field summary")
		}
	}
}

func TestFilingReplacedProfileHints(t *testing.T) {
	for _, slot := range []string{"subject", "subject_principal", "applet_principal", "legal_person", "contact"} {
		profile := func(value string) (f wxopen.CombinedData) {
			switch slot {
			case "subject":
				f.ICPSubject.BaseInfo.Address = value
			case "subject_principal":
				f.ICPSubject.PrincipalInfo.Name = value
			case "applet_principal":
				f.ICPApplets.PrincipalInfo.Name = value
			case "legal_person":
				f.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: value}
			case "contact":
				f.AuthData.ContactInfo.Name = value
			}
			return f
		}
		for _, mode := range []string{"edit", "reuse"} {
			for _, stage := range []string{"refill", "preparing", "draft"} {
				t.Run(slot+"/"+mode+"/"+stage, func(t *testing.T) {
					a := application{State: stage, Refs: map[string]string{slot: "1"}}
					a.Form = profile("旧值")
					if mode == "reuse" {
						a.useProfile(slot, slot, profile("新值"))
					} else if err := a.edit(profile("新值")); err != nil {
						t.Fatal(err)
					}
					reason := "请补充营业执照"
					if stage == "refill" {
						reason = "请补充旧值的证明"
					}
					a.authHint(reason)
					a.redactHints()
					wantOriginal := stage == "preparing" || stage == "draft"
					if len(a.Hints) != 1 || strings.Contains(a.Hints[0].Error, "旧值") || (a.Hints[0].Error == reason) != wantOriginal {
						t.Fatal("unexpected handling of WeChat feedback", a.Hints)
					}
				})
			}
		}
	}
}

func TestFilingEmergencyContactHints(t *testing.T) {
	for key, want := range map[string]string{
		"icp_applets.emergency_contact":                "小程序负责人",
		"主体紧急联系人":                                      "主体负责人",
		"icp_applets.principal_info.emergency_contact": "小程序负责人",
		"icp_subject.principal_info.emergency_contact": "主体负责人",
		"小程序负责人紧急联系人":                                  "小程序负责人",
		"主体负责人紧急联系人":                                   "主体负责人",
		"auth_data.contact_info.mobile":                "认证联系人",
	} {
		if got := hintLabel(key); got != want {
			t.Errorf("%s mapped to %s, want %s", key, got, want)
		}
	}
}

func TestFilingDraftRemovalKeepsFutureHints(t *testing.T) {
	a := application{State: "draft", Refs: map[string]string{"license": "1"}}
	a.removeSlot("license")
	a.State = "auth_review"
	a.authResult(wxopen.VerificationResult{ApplyStatus: num(3), RefillReason: "请补充营业执照"})
	a.redactHints()
	if len(a.Hints) != 1 || a.Hints[0].Error != "请补充营业执照" {
		t.Fatal("suppressed feedback for an unrelated submission")
	}
}
