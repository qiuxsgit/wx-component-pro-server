package mpfiling

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

func TestDraftIdentityChange(t *testing.T) {
	old := wxopen.FilingPrincipal{Name: "甲", Mobile: "13800000000", CertificateType: 1, CertificateNumber: "1234567890", CertificateValidityDateEnd: "20301231"}
	for _, field := range []string{"name", "type", "number", "mobile", "address"} {
		t.Run(field, func(t *testing.T) {
			a := application{VerifyTaskID: "verify", Refs: map[string]string{"applet_principal": "42", "applet_front": "43", "applet_back": "44", "subject_front": "45"}}
			a.Form.ICPApplets.PrincipalInfo = old
			a.SMSVerified = true
			next := a.Form
			p := &next.ICPApplets.PrincipalInfo
			p.CertificateNumber = mask(p.CertificateNumber)
			p.Mobile = mask(p.Mobile)
			switch field {
			case "name":
				p.Name = "乙"
			case "type":
				p.CertificateType = 2
			case "number":
				p.CertificateNumber = "0987654321"
			case "mobile":
				p.Mobile = "13900000000"
			case "address":
				next.ICPSubject.BaseInfo.Address = "新地址"
			}
			if err := a.edit(next); err != nil {
				t.Fatal(err)
			}
			got := a.Form.ICPApplets.PrincipalInfo
			if field == "address" {
				if got != old || a.VerifyTaskID != "verify" || a.Refs["applet_front"] != "43" || !a.SMSVerified {
					t.Fatal("unrelated edit changed identity")
				}
				return
			}
			if a.SMSVerified || a.Refs["applet_principal"] != "" || a.Refs["subject_front"] != "45" {
				t.Fatal("identity reuse or sms not invalidated")
			}
			if field == "mobile" {
				if got.Mobile != p.Mobile || a.Refs["applet_front"] != "43" {
					t.Fatal("mobile replacement")
				}
				return
			}
			if got.Mobile == old.Mobile || a.VerifyTaskID != "" || a.Refs["applet_front"] != "" || a.Refs["applet_back"] != "" || got.CertificateNumber == old.CertificateNumber || got.CertificateValidityDateEnd != "" {
				t.Fatal("old identity survived")
			}
		})
	}
}

func TestDraftMaskedFields(t *testing.T) {
	var a application
	a.Form.ICPSubject.PrincipalInfo.Mobile = "13800000000"
	a.Form.ICPSubject.PrincipalInfo.CertificateNumber = "ABC123456789"
	a.Form.AuthData.InvoiceInfo = &wxopen.AuthInvoice{VAT: &wxopen.AuthVATInvoice{BankAccount: "100089123456"}}
	d := a.draft(Scope{Manage: true})
	if d.Form.AuthData.InvoiceInfo.VAT.BankAccount == "100089123456" || a.Form.AuthData.InvoiceInfo.VAT.BankAccount != "100089123456" {
		t.Fatal("mask or copy")
	}
	if err := a.edit(d.Form); err != nil || a.Form.AuthData.InvoiceInfo.VAT.BankAccount != "100089123456" {
		t.Fatal("masked round trip", err)
	}
	for _, mobile := range []string{"138****0001", "1380", "*****"} {
		d.Form.ICPSubject.PrincipalInfo.Mobile = mobile
		if err := a.edit(d.Form); err == nil {
			t.Errorf("accepted %q", mobile)
		}
	}
}

func TestFilingTerminalSnapshot(t *testing.T) {
	for _, state := range []string{"passed", "failed", "closed", "pending", "unknown", "refill", "auth_passed_icp_pending"} {
		a := application{State: state, Reason: "核实已结束", Refs: map[string]string{"license": "1"}, VerifyTaskID: "face"}
		a.PayURL = "private"
		terminal, err := a.prepareSave(Scope{Platform: true})
		want := state == "passed" || state == "failed" || state == "closed"
		if err != nil || terminal != want || (a.Refs == nil) != want || (a.VerifyTaskID == "") != want || (a.PayURL == "") != want {
			t.Fatalf("state %s terminal=%v err=%v", state, terminal, err)
		}
	}
	a := application{State: "closed"}
	if _, err := a.prepareSave(Scope{Platform: true}); err == nil {
		t.Fatal("no confirmation basis")
	}
	a.Reason = "核实已结束"
	if _, err := a.prepareSave(Scope{}); err == nil {
		t.Fatal("non-platform closure")
	}
}

func TestFilingIdentityAttachments(t *testing.T) {
	a := application{Refs: map[string]string{"applet_front:1": "123", "subject_front:1": "124"}}
	a.Media = map[string]string{"applet_front:1": "media"}
	a.Form.ICPApplets.PrincipalInfo.Name = "甲"
	next := a.Form
	next.ICPApplets.PrincipalInfo.Name = "乙"
	if err := a.edit(next); err != nil {
		t.Fatal(err)
	}
	if a.Refs["applet_front:1"] != "" || a.Media["applet_front:1"] != "" || a.Refs["subject_front:1"] == "" {
		t.Fatal("attachment survived identity change")
	}
}

func TestFilingPartialIdentity(t *testing.T) {
	for _, field := range []string{"name", "type", "number"} {
		t.Run(field, func(t *testing.T) {
			a := application{Refs: map[string]string{"subject_front": "11", "subject_back": "12", "subject_authorization": "13"}, VerifyTaskID: "old"}
			a.Media = map[string]string{"subject_front": "media"}
			p := wxopen.FilingPrincipal{Name: "甲", CertificateType: 1, CertificateNumber: "11112222", CertificateValidityDateEnd: "20310101"}
			switch field {
			case "name":
				p.Name = ""
			case "type":
				p.CertificateType = 0
			case "number":
				p.CertificateNumber = ""
			}
			a.Form.ICPSubject.PrincipalInfo = p
			next := a.draft(Scope{Manage: true}).Form
			principal := &next.ICPSubject.PrincipalInfo
			switch field {
			case "name":
				principal.Name = "乙"
			case "type":
				principal.CertificateType = 2
			case "number":
				principal.CertificateNumber = "77778888"
			}
			if err := a.edit(next); err != nil {
				t.Fatal(err)
			}
			if a.VerifyTaskID != "" || len(a.Media) != 0 || len(a.Refs) != 0 || a.Form.ICPSubject.PrincipalInfo.CertificateNumber == "11112222" || a.Form.ICPSubject.PrincipalInfo.CertificateValidityDateEnd != "" {
				t.Fatal("partial identity retained old proof")
			}
		})
	}
	var a application
	var form wxopen.CombinedData
	p := &form.ICPApplets.PrincipalInfo
	p.Name = "甲"
	p.Mobile = "13800000000"
	if err := a.edit(form); err != nil {
		t.Fatal(err)
	}
	p.CertificateType = 1
	if err := a.edit(form); err != nil {
		t.Fatal(err)
	}
	p.CertificateNumber = "123456"
	if err := a.edit(form); err != nil || a.Form.ICPApplets.PrincipalInfo != *p {
		t.Fatal("ordinary first entry discarded fields", err)
	}
}

func TestFilingRemoveSubject(t *testing.T) {
	a := application{Refs: map[string]string{"subject": "1", "subject_principal": "2", "applet_principal": "3", "subject_back": "4", "applet_front:1": "5", "legal_person": "6", "contact": "7", "holding_photo": "8", "license": "9", "residence_permit": "10"}, VerifyTaskID: "old"}
	a.Form.ICPSubject.PrincipalInfo.Name = "甲"
	a.Form.ICPApplets.PrincipalInfo.Name = "乙"
	a.Form.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: "丙"}
	a.Form.AuthData.ContactInfo.Name = "丁"
	a.Media = map[string]string{"applet_front:1": "media", "license": "media", "residence_permit": "permit"}
	a.removeSlot("subject")
	if len(a.Refs) != 0 || len(a.Media) != 0 || a.VerifyTaskID != "" || a.Form.ICPSubject.PrincipalInfo.Name != "" || a.Form.ICPApplets.PrincipalInfo.Name != "" || a.Form.ICPSubject.LegalPersonInfo != nil || a.Form.AuthData.ContactInfo.Name != "" {
		t.Fatal("removed subject retained identity")
	}
}

func TestFilingSubjectKeepsFreshPeople(t *testing.T) {
	var a application
	a.Form.ICPSubject.BaseInfo.Name = "初始"
	a.Form.ICPSubject.PrincipalInfo = wxopen.FilingPrincipal{Name: "旧负责人", CertificateNumber: "12345678", Mobile: "13800000000"}
	next := a.draft(Scope{Manage: true}).Form
	next.ICPSubject.OrganizeInfo.CertificateNumber = "NEW"
	next.ICPSubject.PrincipalInfo.Name = "新负责人"
	next.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: "新法人", CertificateNumber: "23456789"}
	next.ICPApplets.PrincipalInfo = wxopen.FilingPrincipal{Name: "首次填写", Mobile: "13900000000", CertificateNumber: "99887766"}
	next.AuthData.ContactInfo = wxopen.AuthContact{Name: "新联系人", Mobile: "13600000000"}
	if err := a.edit(next); err != nil {
		t.Fatal(err)
	}
	p := a.Form.ICPSubject.PrincipalInfo
	if p.Name != "新负责人" || p.CertificateNumber != "" || p.Mobile != "" {
		t.Fatal("lost new name or kept old masked values")
	}
	if a.Form.ICPSubject.LegalPersonInfo == nil || *a.Form.ICPSubject.LegalPersonInfo != *next.ICPSubject.LegalPersonInfo || a.Form.ICPApplets.PrincipalInfo != next.ICPApplets.PrincipalInfo || a.Form.AuthData.ContactInfo != next.AuthData.ContactInfo {
		t.Fatal("discarded new people")
	}
}

func TestFilingRemovedLegalPersonStaysRequired(t *testing.T) {
	a := application{Refs: map[string]string{"legal_person": "1", "subject_authorization": "2", "applet_authorization": "3", "subject_front": "4"}, VerifyTaskID: "task"}
	a.Media = map[string]string{"subject_authorization": "first", "applet_authorization": "second", "subject_front": "front"}
	a.VerifiedTask = "task"
	a.Form.ICPSubject.PrincipalInfo.Name = "负责人"
	a.Form.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: "独立法人", CertificateNumber: "123456"}
	a.removeSlot("legal_person")
	if p := a.Form.ICPSubject.LegalPersonInfo; p == nil || *p != (wxopen.FilingLegalPerson{}) {
		t.Fatal("removed legal person must remain blank, not default to principal")
	}
	if a.VerifyTaskID != "" || a.VerifiedTask != "" || len(a.Refs) != 1 || len(a.Media) != 1 || a.Refs["subject_front"] != "4" || a.Media["subject_front"] != "front" {
		t.Fatal("expected both authorization letters and verification to be cleared, but unrelated proof kept")
	}
	next := a.draft(Scope{Manage: true}).Form
	next.ICPSubject.LegalPersonInfo = nil
	if err := a.edit(next); err != nil || a.Form.ICPSubject.LegalPersonInfo != nil {
		t.Fatal("explicitly choosing the principal as legal person failed", err)
	}
}

func TestFilingPhoneChange(t *testing.T) {
	for _, field := range []string{"subject", "applet", "contact", "reuse"} {
		for _, stage := range []string{"combined", "passed", "icp"} {
			t.Run(field+"/"+stage, func(t *testing.T) {
				a := application{State: "preparing", Kind: "combined", VerifyTaskID: "old", Refs: map[string]string{"subject_front": "1", "applet_front": "2"}}
				a.VerifyAt, a.VerifiedTask, a.SMSVerified = time.Now(), "old", true
				if stage == "icp" {
					a.Kind = "icp"
				}
				a.AuthPassed = stage == "passed"
				a.Form.AuthData.ContactInfo.Mobile = "13000000000"
				next := a.draft(Scope{Manage: true}).Form
				switch field {
				case "subject":
					next.ICPSubject.PrincipalInfo.Mobile = "13800000000"
				case "applet":
					next.ICPApplets.PrincipalInfo.Mobile = "13800000000"
				case "contact", "reuse":
					next.AuthData.ContactInfo.Mobile = "13800000000"
				}
				if field == "reuse" {
					a.useProfile("contact", "contact", next)
				} else if err := a.edit(next); err != nil {
					t.Fatal(err)
				}
				if len(a.Refs) != 2 {
					t.Fatal("mobile edit removed certificates")
				}
				if stage != "combined" {
					if a.VerifyTaskID != "old" {
						t.Fatal("unnecessary new face verification")
					}
					return
				}
				if a.VerifyTaskID != "" || a.VerifiedTask != "" || !slices.Contains(a.progress(Scope{Manage: true}).Actions, "verify") {
					t.Fatal("old verification survived phone change")
				}
			})
		}
	}
}

func TestFilingLegalIdentityChange(t *testing.T) {
	for _, field := range []string{"name", "number", "reuse", "switch", "principal", "reusePrincipal"} {
		t.Run(field, func(t *testing.T) {
			a := application{Refs: map[string]string{"subject_authorization": "1", "applet_authorization": "2", "applet_front": "3"}, VerifyTaskID: "old"}
			a.Media = map[string]string{"subject_authorization": "m1", "applet_authorization": "m2", "applet_front": "m3"}
			if field != "principal" && field != "reusePrincipal" {
				a.Form.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{Name: "甲", CertificateNumber: "123456"}
			}
			next := a.draft(Scope{Manage: true}).Form
			switch field {
			case "name":
				next.ICPSubject.LegalPersonInfo.Name = "乙"
			case "number":
				next.ICPSubject.LegalPersonInfo.CertificateNumber = "345678"
			case "switch":
				next.ICPSubject.LegalPersonInfo = nil
			case "principal":
				next.ICPSubject.PrincipalInfo.Name = "乙"
			case "reuse":
				a.useProfile("legal_person", "legal_person", wxopen.CombinedData{})
			case "reusePrincipal":
				a.useProfile("subject_principal", "subject_principal", wxopen.CombinedData{})
			}
			if field != "reuse" && field != "reusePrincipal" {
				if err := a.edit(next); err != nil {
					t.Fatal(err)
				}
			}
			if a.VerifyTaskID != "" || len(a.Refs) != 1 || len(a.Media) != 1 || a.Refs["applet_front"] != "3" || a.Media["applet_front"] != "m3" {
				t.Fatal("old authorization survived")
			}
		})
	}
}

func TestFilingStaleConditionalSave(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	m.ExpectBegin()
	m.ExpectExec("UPDATE mp_filing_application").WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectRollback()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	a := application{State: "discarded", Revision: 3}
	if err := new(Repository).save(t.Context(), tx, Scope{}, &a); !errors.Is(err, ErrConflict) || a.Revision != 3 {
		t.Error("empty update accepted", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
