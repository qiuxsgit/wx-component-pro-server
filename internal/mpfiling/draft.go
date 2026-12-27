package mpfiling

import (
	"context"
	"database/sql"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var mobileRE = regexp.MustCompile(`^1[0-9]{10}$`)

func mask(v string) string {
	if v == "" {
		return ""
	}
	runes := []rune(v)
	if len(runes) <= 4 {
		return "****"
	}
	return "****" + string(runes[len(runes)-4:])
}

// 每项掩码只允许沿用该位置的原值；可选嵌套对象先复制，避免改写服务器快照。
func secrets(f *wxopen.CombinedData) map[string]*string {
	fields := map[string]*string{
		"contact":           &f.AuthData.ContactInfo.Mobile,
		"license":           &f.ICPSubject.OrganizeInfo.CertificateNumber,
		"subject":           &f.ICPSubject.PrincipalInfo.CertificateNumber,
		"subject_mobile":    &f.ICPSubject.PrincipalInfo.Mobile,
		"subject_emergency": &f.ICPSubject.PrincipalInfo.EmergencyContact,
		"applet":            &f.ICPApplets.PrincipalInfo.CertificateNumber,
		"applet_mobile":     &f.ICPApplets.PrincipalInfo.Mobile,
		"applet_emergency":  &f.ICPApplets.PrincipalInfo.EmergencyContact,
	}
	if f.ICPSubject.LegalPersonInfo != nil {
		v := *f.ICPSubject.LegalPersonInfo
		fields["legal"] = &v.CertificateNumber
		f.ICPSubject.LegalPersonInfo = &v
	}
	if f.AuthData.InvoiceInfo != nil {
		inv := *f.AuthData.InvoiceInfo
		if inv.VAT != nil {
			v := *inv.VAT
			fields["vat"] = &v.ID
			fields["bank"] = &v.BankAccount
			fields["phone"] = &v.EnterprisePhone
			inv.VAT = &v
		}
		if inv.Electronic != nil {
			v := *inv.Electronic
			fields["electronic"] = &v.ID
			inv.Electronic = &v
		}
		f.AuthData.InvoiceInfo = &inv
	}
	return fields
}

func (a application) draft(s Scope) Draft {
	d := Draft{ID: strconv.FormatInt(a.ID, 10), Revision: a.Revision, Kind: a.Kind, Step: a.Step, State: a.State, UpdatedAt: a.UpdatedAt, UpdatedBy: a.UpdatedBy}
	if !s.Manage {
		return d
	}
	d.Form = a.Form
	for _, p := range secrets(&d.Form) {
		*p = mask(*p)
	}
	d.Refs = maps.Clone(a.Refs)
	if !s.View {
		for slot := range d.Refs {
			d.Refs[slot] = "bound"
		}
	}
	return d
}

func (a *application) clearVerification() {
	a.VerifiedTask, a.FailedTask = "", ""
	a.VerifyTaskID, a.VerifyURL, a.VerifyAt, a.SMSVerified = "", "", time.Time{}, false
}

func (a *application) phoneChanged() {
	a.SMSVerified = false
	if a.Kind == "combined" && !a.AuthPassed {
		a.clearVerification()
	}
}

func (a *application) clearAuthorizations() {
	a.unbind("subject_authorization")
	a.unbind("applet_authorization")
	a.clearVerification()
}

func (a *application) clearPrincipalProof(role string) {
	for _, slot := range []string{role + "_front", role + "_back", role + "_authorization", "holding_photo"} {
		a.unbind(slot)
	}
	if role == "subject" && a.Form.ICPSubject.LegalPersonInfo == nil {
		a.unbind("applet_authorization")
	}
	a.clearVerification()
}

func (a *application) unbind(slot string) {
	// 补件替换后再从资料库删除旧条目时，已无法通过引用找到本申请。
	if a.State != "draft" && a.State != "preparing" && a.Refs[slot] != "" {
		a.RestrictHints = true
		a.redactHints()
	}
	delete(a.Refs, slot)
	delete(a.Media, slot)
	for key := range a.Refs {
		if strings.HasPrefix(key, slot+":") {
			delete(a.Refs, key)
			delete(a.Media, key)
		}
	}
}

func (a *application) changePrincipal(role string, old wxopen.FilingPrincipal, p *wxopen.FilingPrincipal) {
	p.CertificatePhotoFront, p.CertificatePhotoBack, p.AuthorizationLetter, p.VerifyTaskID = "", "", "", ""
	if old == *p {
		return
	}
	a.unbind(role + "_principal")
	if old.Name == p.Name && old.CertificateType == p.CertificateType && old.CertificateNumber == p.CertificateNumber {
		if old.Mobile != p.Mobile {
			a.phoneChanged()
		}
		return
	}
	// 分步补齐身份也必须撤销之前的证件与核验。首次填写不打断已录入的联系方式。
	hadProof := old.CertificateNumber != "" || a.VerifyTaskID != ""
	before := len(a.Refs)
	a.clearPrincipalProof(role)
	if !hadProof && before == len(a.Refs) && (old.Name == "" || old.Name == p.Name) && (old.CertificateType == 0 || old.CertificateType == p.CertificateType) {
		return
	}
	clearInheritedProof(old, p)
}

func clearInheritedProof(old wxopen.FilingPrincipal, p *wxopen.FilingPrincipal) {
	if old.Mobile == p.Mobile {
		p.Mobile = ""
	}
	if old.EmergencyContact == p.EmergencyContact {
		p.EmergencyContact = ""
	}
	if old.Email == p.Email {
		p.Email = ""
	}
	if old.CertificateNumber == p.CertificateNumber {
		p.CertificateNumber = ""
	}
	if old.CertificateValidityDateStart == p.CertificateValidityDateStart {
		p.CertificateValidityDateStart = ""
	}
	if old.CertificateValidityDateEnd == p.CertificateValidityDateEnd {
		p.CertificateValidityDateEnd = ""
	}
}

// 主体变更只清除沿用的人员和证明。同次录入的新人员应随表单保存。
func (a *application) clearSubjectLinks(old wxopen.CombinedData, f *wxopen.CombinedData) {
	clearPerson := func(before wxopen.FilingPrincipal, p *wxopen.FilingPrincipal) {
		if before.Name == p.Name && before.CertificateNumber == p.CertificateNumber {
			p.Name = ""
			if before.CertificateType == p.CertificateType {
				p.CertificateType = 0
			}
		}
		clearInheritedProof(before, p)
	}
	clearPerson(old.ICPSubject.PrincipalInfo, &f.ICPSubject.PrincipalInfo)
	clearPerson(old.ICPApplets.PrincipalInfo, &f.ICPApplets.PrincipalInfo)
	if before, after := old.ICPSubject.LegalPersonInfo, f.ICPSubject.LegalPersonInfo; before != nil && after != nil {
		if *before == *after {
			f.ICPSubject.LegalPersonInfo = nil
		} else if before.CertificateNumber == after.CertificateNumber {
			after.CertificateNumber = ""
		}
	}
	contact := &f.AuthData.ContactInfo
	if old.AuthData.ContactInfo.Name == contact.Name {
		contact.Name = ""
	}
	if old.AuthData.ContactInfo.Email == contact.Email {
		contact.Email = ""
	}
	if old.AuthData.ContactInfo.Mobile == contact.Mobile {
		contact.Mobile = ""
	}
	for _, slot := range []string{
		"license", "legal_person", "contact", "holding_photo", "residence_permit",
		"subject_principal", "subject_front", "subject_back", "subject_authorization",
		"applet_principal", "applet_front", "applet_back", "applet_authorization",
	} {
		a.unbind(slot)
	}
	a.clearVerification()
}

func (a *application) edit(next wxopen.CombinedData) error {
	old := a.Form
	previous := secrets(&old)
	for key, v := range secrets(&next) {
		if strings.ContainsAny(*v, "*•＊") {
			if previous[key] == nil || *v != mask(*previous[key]) {
				return ErrInvalidDraft
			}
			*v = *previous[key]
		}
	}
	for _, phone := range []string{next.AuthData.ContactInfo.Mobile, next.ICPSubject.PrincipalInfo.Mobile, next.ICPApplets.PrincipalInfo.Mobile} {
		if phone != "" && !mobileRE.MatchString(phone) {
			return ErrInvalidDraft
		}
	}
	// 表单只接受文本、选项。凭据、材料、账号标识和服务商参数由服务端注入。
	auth := &next.AuthData
	auth.PayType, auth.TaskID, auth.ThirdPartyPhone = 2, "", ""
	auth.Qualification, auth.QualificationOther, auth.AuthIdentMaterial, auth.AccountSupplemental = "", nil, nil, nil
	next.ICPSubject.OrganizeInfo.CertificatePhoto = ""
	next.ICPSubject.PersonalInfo = nil
	next.ICPMaterials = wxopen.FilingMaterials{}
	base := &next.ICPApplets.BaseInfo
	base.AppID = ""
	base.NRLXDetails = slices.Clone(base.NRLXDetails)
	for i := range base.NRLXDetails {
		base.NRLXDetails[i].Media = ""
	}
	a.changePrincipal("subject", old.ICPSubject.PrincipalInfo, &next.ICPSubject.PrincipalInfo)
	a.changePrincipal("applet", old.ICPApplets.PrincipalInfo, &next.ICPApplets.PrincipalInfo)
	if old.ICPSubject.BaseInfo != next.ICPSubject.BaseInfo || old.ICPSubject.OrganizeInfo != next.ICPSubject.OrganizeInfo {
		a.unbind("subject")
		before, after := old.ICPSubject.OrganizeInfo, &next.ICPSubject.OrganizeInfo
		if old.ICPSubject.BaseInfo.Name != next.ICPSubject.BaseInfo.Name || old.ICPSubject.BaseInfo.Type != next.ICPSubject.BaseInfo.Type || before.CertificateType != after.CertificateType || before.CertificateNumber != after.CertificateNumber {
			if before.CertificateNumber == after.CertificateNumber {
				after.CertificateNumber = ""
			}
			a.clearSubjectLinks(old, &next)
		}
	}
	if old.AuthData.ContactInfo != next.AuthData.ContactInfo {
		a.unbind("contact")
		if old.AuthData.ContactInfo.Name != "" && old.AuthData.ContactInfo.Name != auth.ContactInfo.Name {
			if old.AuthData.ContactInfo.Mobile == auth.ContactInfo.Mobile {
				auth.ContactInfo.Mobile = ""
			}
			if old.AuthData.ContactInfo.Email == auth.ContactInfo.Email {
				auth.ContactInfo.Email = ""
			}
		}
		if old.AuthData.ContactInfo.Mobile != next.AuthData.ContactInfo.Mobile {
			a.phoneChanged()
		}
	}
	before, after := old.ICPSubject.LegalPersonInfo, next.ICPSubject.LegalPersonInfo
	if (before == nil) != (after == nil) || (before != nil && *before != *after) {
		a.unbind("legal_person")
		a.clearAuthorizations()
		if before != nil && after != nil && before.Name != after.Name && before.CertificateNumber == after.CertificateNumber {
			after.CertificateNumber = ""
		}
	}
	a.Form = next
	return nil
}

func (r *Repository) SaveDraft(ctx context.Context, s Scope, in DraftInput) (Draft, error) {
	return r.saveDraft(ctx, s, in, nil)
}

func (r *Repository) saveDraft(ctx context.Context, s Scope, in DraftInput, subjects []wxopen.FilingOption) (Draft, error) {
	if in.Step < 1 || in.Step > 4 || !slices.Contains([]string{"icp", "auth", "combined", "annual"}, in.Kind) {
		return Draft{}, ErrInvalidDraft
	}
	if len(in.Reuse) > 0 && !s.View {
		return Draft{}, ErrScope
	}
	a, err := r.withDraft(ctx, s, in.Kind, func(tx *sql.Tx, a *application) error {
		if in.ID == "" && in.Revision == 0 {
			if a.ID != 0 {
				return nil
			}
			if err := r.insertDraft(ctx, tx, s, a); err != nil {
				return err
			}
		} else if a.ID == 0 || in.ID != strconv.FormatInt(a.ID, 10) || a.Revision != in.Revision || a.Kind != in.Kind {
			return ErrConflict
		}
		if !a.editable() {
			return ErrConflict
		}
		previous := a.Form
		if err := a.edit(in.Form); err != nil {
			return err
		}
		a.Step = in.Step
		// 先移除原主体，再按资料 ID 加锁，保证同次显式选择的人员不会因排序被清掉。
		if id := in.Reuse["subject"]; id != "" && id != a.Refs["subject"] {
			a.unbind("subject")
			a.clearSubjectLinks(previous, &a.Form)
		}
		for _, slot := range in.Remove {
			if _, ok := in.Reuse[slot]; ok {
				return ErrInvalidDraft
			}
			a.removeSlot(slot)
		}
		if err := r.lockMaterials(ctx, tx, s, a, in.Reuse); err != nil {
			return err
		}
		if subjects != nil {
			a.Form.AuthData.CustomerType = combinedCustomerType(option(subjects, a.Form.ICPSubject.BaseInfo.Type).Name)
			if a.Form.AuthData.CustomerType == 0 {
				return invalid("二合一仅支持个人、企业和个体工商户，请重新选择主体")
			}
		}
		if err := r.storeProfiles(ctx, tx, s, a); err != nil {
			return err
		}
		return r.save(ctx, tx, s, a)
	})
	if err != nil {
		return Draft{}, err
	}
	return a.draft(s), nil
}

func (a *application) editable() bool {
	return !a.Sending && (a.State == "draft" || a.State == "refill" || a.State == "preparing")
}

func (r *Repository) GetDraft(ctx context.Context, s Scope) (Draft, error) {
	a, err := r.withDraft(ctx, s, "", func(*sql.Tx, *application) error { return nil })
	if err != nil {
		return Draft{}, err
	}
	return a.draft(s), nil
}

func (r *Repository) DeleteDraft(ctx context.Context, s Scope, id, revision int64) error {
	return r.discard(ctx, s, id, revision, "draft")
}

// FinishPreparation 只结束尚无微信申请的核身准备，不关闭已提交订单。
func (r *Repository) FinishPreparation(ctx context.Context, s Scope, id, revision int64) error {
	return r.discard(ctx, s, id, revision, "preparing")
}

func (r *Repository) discard(ctx context.Context, s Scope, id, revision int64, state string) error {
	_, err := r.withDraft(ctx, s, "", func(tx *sql.Tx, a *application) error {
		if a.ID != id || a.Revision != revision || a.State != state || a.Sending || a.TaskID != "" || a.ProcedureID != "" || a.OrderID != "" {
			return ErrConflict
		}
		a.State = "discarded"
		return r.save(ctx, tx, s, a)
	})
	return err
}

func (r *Repository) BeginSubmit(ctx context.Context, s Scope, id, revision int64) error {
	_, err := r.reserve(ctx, s, id, revision, "submitting")
	return err
}

func (r *Repository) reserve(ctx context.Context, s Scope, id, revision int64, state string) (application, error) {
	return r.withDraft(ctx, s, "", func(tx *sql.Tx, a *application) error {
		if a.ID != id || a.Revision != revision || !a.editable() {
			return ErrConflict
		}
		if err := r.lockMaterials(ctx, tx, s, a, nil); err != nil {
			return err
		}
		a.State, a.Sending = state, true
		a.Reservation = a.Revision + 1
		return r.save(ctx, tx, s, a)
	})
}

func isPrincipal(slot string) bool { return slot == "subject_principal" || slot == "applet_principal" }

func profileCategory(slot string) string {
	switch slot {
	case "subject":
		return "subject"
	case "subject_principal", "applet_principal", "legal_person", "contact":
		return "person"
	}
	return ""
}

// 每个条目只存本资料位的文本，不复制独立证件、核验或其他人的信息。
func validatedProfile(form wxopen.CombinedData, slot string) (wxopen.CombinedData, bool) {
	var profile wxopen.CombinedData
	switch slot {
	case "subject":
		base, org := form.ICPSubject.BaseInfo, form.ICPSubject.OrganizeInfo
		profile.ICPSubject.BaseInfo, profile.ICPSubject.OrganizeInfo = base, org
		return profile, base.Type > 0 && strings.TrimSpace(base.Name) != "" && base.Province != "" && base.City != "" && base.District != "" && strings.TrimSpace(base.Address) != "" && org.CertificateType > 0 && strings.TrimSpace(org.CertificateNumber) != "" && strings.TrimSpace(org.CertificateAddress) != ""
	case "applet_principal", "subject_principal":
		p := form.ICPApplets.PrincipalInfo
		if slot == "subject_principal" {
			p = form.ICPSubject.PrincipalInfo
			profile.ICPSubject.PrincipalInfo = p
		} else {
			profile.ICPApplets.PrincipalInfo = p
		}
		return profile, validatePrincipal(p) == nil
	case "legal_person":
		p := form.ICPSubject.LegalPersonInfo
		profile.ICPSubject.LegalPersonInfo = p
		return profile, p != nil && strings.TrimSpace(p.Name) != "" && strings.TrimSpace(p.CertificateNumber) != ""
	case "contact":
		c := form.AuthData.ContactInfo
		profile.AuthData.ContactInfo = c
		return profile, strings.TrimSpace(c.Name) != "" && validEmail(c.Email) && mobileRE.MatchString(c.Mobile)
	}
	return profile, false
}

func (a *application) useProfile(slot, from string, profile wxopen.CombinedData) {
	a.unbind(slot)
	switch slot {
	case "subject":
		if a.Kind == "combined" {
			a.Form.AuthData.CustomerType = 0
		}
		a.Form.ICPSubject.BaseInfo = profile.ICPSubject.BaseInfo
		a.Form.ICPSubject.OrganizeInfo = profile.ICPSubject.OrganizeInfo
	case "subject_principal", "applet_principal":
		p := profile.ICPApplets.PrincipalInfo
		if from == "subject_principal" {
			p = profile.ICPSubject.PrincipalInfo
		}
		role := strings.TrimSuffix(slot, "_principal")
		if role == "subject" {
			a.Form.ICPSubject.PrincipalInfo = p
		} else {
			a.Form.ICPApplets.PrincipalInfo = p
		}
		a.clearPrincipalProof(role)
	case "legal_person":
		a.Form.ICPSubject.LegalPersonInfo = profile.ICPSubject.LegalPersonInfo
		a.clearAuthorizations()
	case "contact":
		if a.Form.AuthData.ContactInfo.Mobile != profile.AuthData.ContactInfo.Mobile {
			a.phoneChanged()
		}
		a.Form.AuthData.ContactInfo = profile.AuthData.ContactInfo
	}
}

func (a *application) removeSlot(slot string) {
	a.unbind(slot)
	if slot == "subject" {
		a.clearSubjectLinks(a.Form, &a.Form)
	}
	if slot == "legal_person" {
		// nil 表示法人就是主体负责人。删除独立资料后应等待补填，不能代替办理人作此选择。
		a.Form.ICPSubject.LegalPersonInfo = &wxopen.FilingLegalPerson{}
		a.clearAuthorizations()
	} else if profileCategory(slot) != "" {
		a.useProfile(slot, slot, wxopen.CombinedData{})
	}
	if strings.HasPrefix(slot, "applet_") || strings.HasPrefix(slot, "subject_") || slot == "license" {
		a.clearVerification()
	}
}
