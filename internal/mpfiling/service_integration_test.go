//go:build integration

package mpfiling_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/callback"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type authServiceFake struct {
	mpfiling.WeChat
	submit, query int
	status        int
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
	return wxopen.VerificationResult{TaskID: id, AppID: "filing_race", ApplyStatus: &f.status, RefillReason: "证件号码 123456789012345678 请更正"}, f.err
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
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30]' WHERE appid=?", s.AppID)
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
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30]' WHERE appid=?", s.AppID)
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
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30]' WHERE appid=?", s.AppID)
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
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30]' WHERE appid=?", s.AppID)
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

func TestFilingDeleteDuringNotice(t *testing.T) {
	db, r, s := filingDB(t)
	testdb.Exec(t, db, "UPDATE authorizer SET func_ids='[18,30]' WHERE appid=?", s.AppID)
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
}
