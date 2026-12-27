//go:build integration

package mpfiling_test

import (
	"database/sql"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/authorizer"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mpfiling"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/testdb"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func filingDB(t *testing.T) (*sql.DB, *mpfiling.Repository, mpfiling.Scope) {
	t.Helper()
	db := testdb.Open(t)
	const tenant int64 = -65321
	const app = "filing_race"
	testdb.Exec(t, db, "INSERT INTO tenant(id,name,owner_account_id,created_at,updated_at) VALUES (?,'filing',?,NOW(6),NOW(6))", tenant, tenant)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant WHERE id=?", tenant) })
	testdb.Exec(t, db, "INSERT INTO account(id,phone,created_at,updated_at) VALUES (?,'13900065321',NOW(6),NOW(6))", tenant)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM account WHERE id=?", tenant) })
	testdb.Exec(t, db, "INSERT INTO tenant_member(id,tenant_id,account_id,role,created_at,updated_at) VALUES (?,?,?,1,NOW(6),NOW(6))", tenant, tenant, tenant)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant_member WHERE id=?", tenant) })
	testdb.Exec(t, db, "INSERT INTO authorizer(id,appid,account_type,tenant_id,tenant_bound_at,func_ids,created_at,updated_at) VALUES (?, ?,2,?,NOW(6),'[18]',NOW(6),NOW(6))", tenant, app, tenant)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM authorizer WHERE appid=?", app) })
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM mp_filing_application WHERE appid=?", app) })
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM mp_filing_material WHERE tenant_id=?", tenant) })
	var bound time.Time
	if err := db.QueryRow("SELECT tenant_bound_at FROM authorizer WHERE appid=?", app).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	return db, mpfiling.NewRepository(db, testdb.IDGen(t, db, "mp_filing_application", "mp_filing_material"), box), mpfiling.Scope{TenantID: tenant, Actor: tenant, AppID: app, Ownership: strconv.FormatInt(bound.UnixMicro(), 10), Manage: true, View: true, Delete: true, UpdatedBy: "测试"}
}

func TestFilingOwnershipRace(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	other, err := sql.Open("mysql", os.Getenv(testdb.DSNEnv))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	owners := authorizer.NewRepository(other, testdb.IDGen(t, db, "authorizer"))
	for _, state := range []string{"pending", "unknown", "refill", "auth_passed_icp_pending", "preparing", "draft"} {
		testdb.Exec(t, db, "INSERT INTO mp_filing_application(id,tenant_id,appid,active_appid,ownership,kind,state) VALUES (?,?,?,?,?,'combined',?)", s.TenantID, s.TenantID, s.AppID, s.AppID, s.Ownership, state)
		_, err = owners.UnbindOwnership(ctx, s.AppID, s.TenantID)
		if state == "draft" {
			if err != nil {
				t.Fatal(err)
			}
			if _, err = owners.ClaimOwnership(ctx, s.AppID, &s.TenantID); err != nil {
				t.Fatal(err)
			}
			var bound time.Time
			if err = db.QueryRow("SELECT tenant_bound_at FROM authorizer WHERE appid=?", s.AppID).Scan(&bound); err != nil {
				t.Fatal(err)
			}
			s.Ownership = strconv.FormatInt(bound.UnixMicro(), 10)
		} else if !errors.Is(err, authorizer.ErrFilingActive) {
			t.Fatalf("%s allowed unbind: %v", state, err)
		}
		testdb.Exec(t, db, "DELETE FROM mp_filing_application WHERE id=?", s.TenantID)
	}
	draft, err := r.SaveDraft(ctx, s, mpfiling.DraftInput{Kind: "auth", Step: 1})
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(draft.ID, 10, 64)
	start := make(chan struct{})
	submit, move := make(chan error, 1), make(chan error, 1)
	go func() { <-start; submit <- r.BeginSubmit(ctx, s, id, draft.Revision) }()
	go func() { <-start; _, err := owners.MoveOwnership(ctx, s.AppID, nil); move <- err }()
	close(start)
	se, me := <-submit, <-move
	if (se == nil) == (me == nil) || (me != nil && !errors.Is(me, authorizer.ErrFilingActive)) || (se != nil && !errors.Is(se, mpfiling.ErrScope)) {
		t.Fatalf("submit=%v move=%v", se, me)
	}
}

func TestFilingDraftPersistence(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	in := mpfiling.DraftInput{Kind: "combined", Step: 2}
	in.Form.ICPApplets.PrincipalInfo = wxopen.FilingPrincipal{Name: "甲", Mobile: "13800000000", CertificateNumber: "1234567890", CertificateType: 1}
	type result struct {
		d   mpfiling.Draft
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() { d, err := r.SaveDraft(ctx, s, in); results <- result{d, err} }()
	}
	first, second := <-results, <-results
	d := first.d
	if first.err != nil || second.err != nil || d.ID == "" || d.ID != second.d.ID || d.Revision != 1 || second.d.Revision != 1 {
		t.Fatalf("concurrent creation: %s %s %v %v", d.ID, second.d.ID, first.err, second.err)
	}
	var ciphertext string
	if err := db.QueryRow("SELECT snapshot_enc FROM mp_filing_application WHERE id=?", d.ID).Scan(&ciphertext); err != nil || ciphertext == "" || strings.Contains(ciphertext, "1234567890") {
		t.Fatal("bad snapshot encryption", err)
	}
	if d.Form.ICPApplets.PrincipalInfo.CertificateNumber == "1234567890" || d.Form.ICPApplets.PrincipalInfo.Mobile == "13800000000" {
		t.Fatal("unmasked draft")
	}
	in.ID = d.ID
	in.Revision = d.Revision
	in.Form = d.Form
	in.Form.ICPSubject.BaseInfo.Address = "new address"
	saved, err := r.SaveDraft(ctx, s, in)
	if err != nil || saved.Revision != 2 {
		t.Fatal("save masked form", err)
	}
	if _, err = r.SaveDraft(ctx, s, in); !errors.Is(err, mpfiling.ErrConflict) {
		t.Fatal("stale draft overwrite", err)
	}
	in.Revision = saved.Revision
	testdb.Exec(t, db, "UPDATE tenant_member SET role=2 WHERE tenant_id=?", s.TenantID)
	if _, err = r.SaveDraft(ctx, s, in); !errors.Is(err, mpfiling.ErrScope) {
		t.Fatal("revoked permission", err)
	}
}

func TestFilingReuseIsolation(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	in := mpfiling.DraftInput{Kind: "icp", Step: 2}
	in.Form.ICPApplets.PrincipalInfo = wxopen.FilingPrincipal{Name: "甲", Mobile: "13800000000", Email: "a@example.org", EmergencyContact: "13900000000", CertificateNumber: "11010519491231002X", CertificateType: 1, CertificateValidityDateStart: "20200101", CertificateValidityDateEnd: "20300101"}
	d, err := r.SaveDraft(ctx, s, in)
	if err != nil || d.Refs["applet_principal"] == "" {
		t.Fatal("save profile", err)
	}
	in.Form = d.Form
	in.Revision = d.Revision
	in.ID = d.ID
	in.Reuse = map[string]string{"subject_principal": d.Refs["applet_principal"]}
	manage := s
	manage.View = false
	if _, err = r.SaveDraft(ctx, manage, in); !errors.Is(err, mpfiling.ErrScope) {
		t.Fatal("manage only selected library", err)
	}
	d, err = r.SaveDraft(ctx, s, in)
	if err != nil || d.Form.ICPSubject.PrincipalInfo.Name != "甲" {
		t.Fatal("explicit reuse", err)
	}
	in.Form = d.Form
	in.Revision = d.Revision
	in.Reuse = nil
	in.Form.ICPApplets.PrincipalInfo.Name = "乙"
	testdb.Exec(t, db, "UPDATE mp_filing_application SET verify_task_id='old' WHERE id=?", d.ID)
	d, err = r.SaveDraft(ctx, manage, in)
	if err != nil || d.Form.ICPApplets.PrincipalInfo.CertificateNumber != "" || d.Refs["applet_principal"] != "" || d.Refs["subject_principal"] != "bound" {
		t.Fatal("identity changed", err)
	}
	var verify string
	if err = db.QueryRow("SELECT verify_task_id FROM mp_filing_application WHERE id=?", d.ID).Scan(&verify); err != nil || verify != "" {
		t.Fatal("old verification", err)
	}
	testdb.Exec(t, db, "UPDATE mp_filing_material SET state='deleting' WHERE tenant_id=?", s.TenantID)
	in.Revision = d.Revision
	in.Form = d.Form
	if _, err = r.SaveDraft(ctx, s, in); !errors.Is(err, mpfiling.ErrMaterial) {
		t.Fatal("deleted reference survived", err)
	}
}

func TestFilingFinishPreparation(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	input := mpfiling.DraftInput{Kind: "icp", Step: 3}
	input.Form.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: "甲", CertificateNumber: "1234567890"}
	d, err := r.SaveDraft(ctx, s, input)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := strconv.ParseInt(d.ID, 10, 64)
	for _, state := range []string{"draft", "submitting", "unknown", "refill", "pending"} {
		testdb.Exec(t, db, "UPDATE mp_filing_application SET state=? WHERE id=?", state, id)
		if err = r.FinishPreparation(ctx, s, id, d.Revision); !errors.Is(err, mpfiling.ErrConflict) {
			t.Fatalf("%s ended: %v", state, err)
		}
	}
	testdb.Exec(t, db, "UPDATE mp_filing_application SET state='preparing',verify_task_id='face',procedure_id='paid' WHERE id=?", id)
	if err = r.FinishPreparation(ctx, s, id, d.Revision); !errors.Is(err, mpfiling.ErrConflict) {
		t.Fatalf("paid preparation ended: %v", err)
	}
	testdb.Exec(t, db, "UPDATE mp_filing_application SET procedure_id='' WHERE id=?", id)
	if err = r.FinishPreparation(ctx, s, id, d.Revision); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err = db.QueryRow("SELECT snapshot_enc IS NULL AND material_refs IS NULL AND verify_task_id='' AND active_appid IS NULL AND EXISTS(SELECT 1 FROM mp_filing_material WHERE tenant_id=? AND state='active') FROM mp_filing_application WHERE id=?", s.TenantID, id).Scan(&ok); err != nil || !ok {
		t.Fatal("preparation retained data or deleted library", err)
	}
}

func TestFilingPlatformScope(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	testdb.Exec(t, db, "INSERT INTO admin_user(id,username,password_hash,created_at,updated_at) VALUES (?,'filing_admin','x',NOW(6),NOW(6))", s.Actor)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM admin_user WHERE id=?", s.Actor) })
	platform, err := r.ScopeFor(ctx, mpfiling.Scope{Actor: s.Actor, Platform: true, AppID: s.AppID})
	if err != nil || !platform.Manage || !platform.View || platform.Delete || platform.Ownership != s.Ownership || platform.TenantID != s.TenantID {
		t.Fatal("platform scope", err)
	}
	d, err := r.SaveDraft(ctx, s, mpfiling.DraftInput{Kind: "icp", Step: 1})
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.GetDraft(ctx, platform)
	if err != nil || d.ID != other.ID {
		t.Fatal("platform draft", err)
	}
	testdb.Exec(t, db, "UPDATE admin_user SET session_version=1 WHERE id=?", s.Actor)
	if _, err = r.GetDraft(ctx, platform); !errors.Is(err, mpfiling.ErrScope) {
		t.Fatal("stale session", err)
	}
}

func TestFilingSubjectChange(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	in := mpfiling.DraftInput{Kind: "combined", Step: 2}
	in.Form.ICPSubject.BaseInfo = wxopen.FilingSubjectBase{Type: 1, Name: "初始", Province: "1", City: "2", District: "3", Address: "地址"}
	in.Form.ICPSubject.OrganizeInfo = wxopen.FilingOrganization{CertificateType: 1, CertificateNumber: "AB12345", CertificateAddress: "地址"}
	in.Form.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: "甲", CertificateNumber: "123456789"}
	in.Form.ICPSubject.PrincipalInfo = wxopen.FilingPrincipal{Name: "乙", CertificateNumber: "2222"}
	in.Form.ICPApplets.PrincipalInfo = wxopen.FilingPrincipal{Name: "丙", CertificateNumber: "3333"}
	d, err := r.SaveDraft(ctx, s, in)
	if err != nil || d.Refs["subject"] == "" || d.Refs["legal_person"] == "" {
		t.Fatal("initial subject", err)
	}
	original, person := d.Refs["subject"], d.Refs["legal_person"]
	testdb.Exec(t, db, "UPDATE mp_filing_application SET verify_task_id='face',material_refs=JSON_SET(material_refs,'$.subject_front','1001','$.applet_back','1002') WHERE id=?", d.ID)
	for i, purpose := range []string{"subject_front", "applet_back"} {
		testdb.Exec(t, db, "INSERT INTO mp_filing_material(id,tenant_id,category,purpose) VALUES (?,?,'file',?)", 1001+i, s.TenantID, purpose)
	}
	manage := s
	manage.View = false
	in.ID, in.Revision, in.Form = d.ID, d.Revision, d.Form
	in.Form.ICPSubject.BaseInfo.Name = "变更"
	in.Form.ICPSubject.OrganizeInfo.CertificateNumber = "NEW123"
	d, err = r.SaveDraft(ctx, manage, in)
	if err != nil || d.Form.ICPSubject.LegalPersonInfo != nil || d.Form.ICPSubject.PrincipalInfo.Name != "" || d.Form.ICPApplets.PrincipalInfo.Name != "" || len(d.Refs) != 1 || d.Refs["subject"] != "bound" {
		t.Fatal("manage-only switched subject with previous identities", err)
	}
	d, err = r.GetDraft(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	replacement := d.Refs["subject"]
	in.Revision, in.Form = d.Revision, d.Form
	in.Reuse = map[string]string{"legal_person": person, "applet_back": "1002"}
	d, err = r.SaveDraft(ctx, s, in)
	if err != nil || d.Form.ICPSubject.LegalPersonInfo == nil {
		t.Fatal("explicit selection", err)
	}
	in.Revision, in.Form = d.Revision, d.Form
	in.Reuse = map[string]string{"subject": original}
	d, err = r.SaveDraft(ctx, s, in)
	if err != nil || d.Form.ICPSubject.LegalPersonInfo != nil || len(d.Refs) != 1 || d.Refs["subject"] != original {
		t.Fatal("subject reuse retained personal proof", err)
	}
	in.Revision, in.Form = d.Revision, d.Form
	in.Reuse = map[string]string{"subject": replacement, "legal_person": person, "applet_back": "1002"}
	d, err = r.SaveDraft(ctx, s, in)
	if err != nil || d.Form.ICPSubject.LegalPersonInfo == nil || d.Refs["legal_person"] != person || d.Refs["applet_back"] != "1002" {
		t.Fatal("explicit re-selection lost when subject ID sorts later", err)
	}
}

func TestFilingPartialIdentitySave(t *testing.T) {
	db, r, s := filingDB(t)
	ctx := t.Context()
	testdb.Exec(t, db, "UPDATE tenant_member SET role=2 WHERE tenant_id=?", s.TenantID)
	testdb.Exec(t, db, "INSERT INTO tenant_role_permission(id,tenant_id,role,permission_key,created_at,updated_at) VALUES(?,?,2,'mp.filing.manage',NOW(6),NOW(6))", s.TenantID, s.TenantID)
	t.Cleanup(func() { testdb.Exec(t, db, "DELETE FROM tenant_role_permission WHERE id=?", s.TenantID) })
	manage, err := r.ScopeFor(ctx, s)
	if err != nil || manage.View || !manage.Manage {
		t.Fatal("expected manage-only actor", err)
	}
	in := mpfiling.DraftInput{Kind: "icp", Step: 2}
	in.Form.ICPApplets.PrincipalInfo = wxopen.FilingPrincipal{CertificateType: 1, CertificateNumber: "12345678"}
	d, err := r.SaveDraft(ctx, manage, in)
	if err != nil {
		t.Fatal(err)
	}
	testdb.Exec(t, db, "INSERT INTO mp_filing_material(id,tenant_id,category,purpose) VALUES(1001,?,'file','applet_front')", s.TenantID)
	testdb.Exec(t, db, "UPDATE mp_filing_application SET verify_task_id='face',material_refs=JSON_OBJECT('applet_front','1001') WHERE id=?", d.ID)
	in.ID, in.Revision, in.Form = d.ID, d.Revision, d.Form
	in.Form.ICPApplets.PrincipalInfo.Name = "新负责人"
	d, err = r.SaveDraft(ctx, manage, in)
	if err != nil || d.Form.ICPApplets.PrincipalInfo.CertificateNumber != "" || d.Refs["applet_front"] != "" {
		t.Fatal("partial identity retained prior certificate or file", err)
	}
	var verify string
	if err = db.QueryRow("SELECT verify_task_id FROM mp_filing_application WHERE id=?", d.ID).Scan(&verify); err != nil || verify != "" {
		t.Fatal("partial identity retained verification", err)
	}
}

func TestFilingSubjectAutosave(t *testing.T) {
	_, r, s := filingDB(t)
	ctx := t.Context()
	in := mpfiling.DraftInput{Kind: "combined", Step: 1}
	in.Form.ICPSubject.BaseInfo.Name = "主体名称"
	d, err := r.SaveDraft(ctx, s, in)
	if err != nil {
		t.Fatal(err)
	}
	in.ID, in.Revision, in.Form = d.ID, d.Revision, d.Form
	in.Form.ICPSubject.OrganizeInfo.CertificateNumber = "NEW123"
	in.Form.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: "法人", CertificateNumber: "987654321"}
	in.Form.ICPSubject.PrincipalInfo = wxopen.FilingPrincipal{Name: "负责人", Mobile: "13800000000", CertificateNumber: "12345678"}
	d, err = r.SaveDraft(ctx, s, in)
	if err != nil || d.Refs["legal_person"] == "" {
		t.Fatal("new legal person was not saved", err)
	}
	d, err = r.GetDraft(ctx, s)
	if err != nil || d.Form.ICPSubject.LegalPersonInfo == nil || d.Form.ICPSubject.LegalPersonInfo.CertificateNumber != "****4321" || d.Form.ICPSubject.PrincipalInfo.CertificateNumber != "****5678" || d.Form.ICPSubject.PrincipalInfo.Name != "负责人" {
		t.Fatal("new personnel missing after reload", err)
	}
}

func TestFilingProfileAutosave(t *testing.T) {
	db, r, s := filingDB(t)
	in := mpfiling.DraftInput{Kind: "icp", Step: 2}
	p := wxopen.FilingPrincipal{Name: "负责人", Mobile: "13900000000", EmergencyContact: "13800000000", Email: "a@example.org", CertificateType: 1, CertificateNumber: "12345678", CertificateValidityDateStart: "20200101", CertificateValidityDateEnd: "长期"}
	for _, field := range []string{"2", "20", "20200230", "expired", "emergency", "email", "complete", "repeat"} {
		next := p
		switch field {
		case "expired":
			next.CertificateValidityDateEnd = "20200102"
		case "emergency":
			next.EmergencyContact = "123"
		case "email":
			next.Email = "a@"
		case "complete", "repeat":
		default:
			next.CertificateValidityDateStart = field
		}
		in.Form.ICPApplets.PrincipalInfo = next
		in.Form.AuthData.ContactInfo = wxopen.AuthContact{Name: "联系", Email: "a@", Mobile: "13800000000"}
		d, err := r.SaveDraft(t.Context(), s, in)
		if err != nil {
			t.Fatal(err)
		}
		in.ID, in.Revision = d.ID, d.Revision
		var count int
		if err = db.QueryRow("SELECT COUNT(*) FROM mp_filing_material WHERE tenant_id=?", s.TenantID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		want := 0
		if field == "complete" || field == "repeat" {
			want = 1
		}
		if count != want {
			t.Errorf("after %s: stored %d want %d", field, count, want)
		}
	}
}
