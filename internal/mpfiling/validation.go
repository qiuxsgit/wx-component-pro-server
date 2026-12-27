package mpfiling

import (
	"context"
	"fmt"
	"maps"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type AccountStatus struct {
	Subject            string    `json:"subject,omitempty"`
	PrincipalType      *int      `json:"principal_type,omitempty"`
	Nickname           string    `json:"nickname,omitempty"`
	Verified           *bool     `json:"verified,omitempty"`
	Annual             *bool     `json:"annual,omitempty"`
	AnnualBegin        int64     `json:"annual_begin,omitempty"`
	AnnualEnd          int64     `json:"annual_end,omitempty"`
	Status             *int      `json:"icp_status,omitempty"`
	Available          *int      `json:"available,omitempty"`
	Canceling          *bool     `json:"is_canceling,omitempty"`
	SMSStatus          *int      `json:"sms_verify_status,omitempty"`
	RecordNumber       string    `json:"record_number,omitempty"`
	AuthError          string    `json:"auth_error,omitempty"`
	ICPError           string    `json:"icp_error,omitempty"`
	CheckedAt          time.Time `json:"checked_at"`
	phone              string
	complete, category bool
	releaseTime        *int64
}

func (svc *Service) account(ctx context.Context, s Scope, p permissions, tok string, checkRename bool) AccountStatus {
	v := AccountStatus{CheckedAt: time.Now(), Subject: p.subject}
	if !p.profile {
		v.AuthError = "请授权基本信息设置权限集 30"
	} else if tok == "" {
		v.AuthError = ErrWeChat.Error()
	} else if b, err := svc.wx.MPBasicInfo(ctx, tok); err != nil || b == nil || b.AppID != s.AppID {
		v.AuthError = ErrWeChat.Error()
	} else {
		v.Subject, v.PrincipalType, v.Nickname = b.PrincipalName, b.PrincipalType, b.Nickname
		if b.Verify != nil {
			v.Verified, v.Annual, v.AnnualBegin, v.AnnualEnd = b.Verify.Qualification, b.Verify.Annual, b.Verify.Begin, b.Verify.End
		}
		if checkRename && p.auth && v.Verified != nil && *v.Verified {
			if released, err := svc.wx.GetMPReleaseTime(ctx, tok); err == nil {
				v.releaseTime = &released
			}
		}
		v.complete = b.Head != nil && b.Head.URL != "" && b.Signature != nil && b.Signature.Signature != "" && b.Nickname != "" && b.RealnameStatus != nil && *b.RealnameStatus == 1
		if p.auth && v.complete {
			cats, err := svc.wx.Categories(ctx, tok)
			v.category = err == nil && cats != nil && slices.ContainsFunc(cats.Categories, func(c wxopen.Category) bool { return c.AuditStatus == 3 })
		}
	}
	if p.auth {
		if phone, err := svc.phone(ctx); err == nil {
			v.phone = phone
		}
	}
	if !p.icp {
		v.ICPError = "请授权权限集 18 或 156"
	} else if tok == "" {
		v.ICPError = ErrWeChat.Error()
	} else if r, err := svc.wx.GetICPEntranceInfo(ctx, tok); err != nil || r.Status == nil {
		v.ICPError = ErrWeChat.Error()
	} else {
		v.Status, v.Available, v.Canceling = r.Status, r.Available, r.IsCanceling
		if *r.Status == 4 {
			v.SMSStatus = r.SMSVerifyStatus
		}
		if *r.Status == 6 {
			order, err := svc.wx.GetOnlineICPOrder(ctx, tok)
			if err == nil {
				for _, app := range order.ICPApplets {
					if app.BaseInfo.AppID == s.AppID || app.BaseInfo.AppID == "" && len(order.ICPApplets) == 1 {
						v.RecordNumber = app.BaseInfo.RecordNumber
						break
					}
				}
			}
			if v.RecordNumber == "" {
				v.ICPError = "已备案，暂未查到该小程序备案号"
			}
		}
	}
	return v
}

const namePermission = "请补充微信认证权限集 31，完成名称检测"

func (v AccountStatus) blocked(p permissions, kind string, refill, authPassed bool) string {
	if kind != "icp" {
		switch {
		case !p.auth:
			return "请授权小程序开发与数据分析权限集 18"
		case !p.name && !authPassed:
			return namePermission
		case v.AuthError != "":
			return v.AuthError
		case v.PrincipalType == nil || (*v.PrincipalType != 0 && *v.PrincipalType != 1):
			return "仅支持个人、企业和个体工商户"
		case v.phone == "":
			return "请平台管理员在系统设置中填写服务商联系电话"
		case refill:
		case v.Verified == nil:
			return "尚未获取微信认证状态"
		case kind == "annual" && (v.Annual == nil || !*v.Annual):
			return "当前不在认证年审期"
		case kind == "auth" && *v.Verified && v.releaseTime == nil:
			return "暂无法核实微信线上版本，请刷新后重试"
		case kind == "auth" && *v.Verified && *v.releaseTime == 0:
			return "已认证，认证改名需已发布小程序"
		case kind == "combined" && *v.Verified:
			return "该小程序已完成认证"
		case kind == "combined" && !v.complete:
			return "请先完成注册，填写小程序名称、头像和简介"
		case kind == "combined" && !v.category:
			return "请确认已有审核通过的类目"
		}
	}
	if kind == "auth" || kind == "annual" {
		return ""
	}
	if p.profile && v.AuthError != "" {
		return v.AuthError
	}
	if v.Status == nil {
		return v.ICPError
	}
	if v.Canceling != nil && *v.Canceling {
		return "正在注销备案"
	}
	switch *v.Status {
	case 2, 4:
		return "微信已有在审备案申请"
	case 6:
		return "该小程序已备案"
	case 1025, 1029:
		return "请先完善小程序基本信息"
	case 1026, 1030:
		return "请先添加审核通过的类目"
	case 1027, 1031:
		return "请先完善基本信息和类目"
	case 1028:
		if kind != "combined" {
			return "请先完成微信认证"
		}
	case 3, 5, 1024:
	default:
		return "请先核对微信备案状态"
	}
	if v.Available == nil || *v.Available != 1 {
		return "微信备案入口暂未开放"
	}
	if v.Subject == "" {
		return "请先同步小程序主体信息"
	}
	return ""
}

func invalid(message string) error { return fmt.Errorf("%w，%s", ErrInvalidDraft, message) }

func (svc *Service) confirmRefill(ctx context.Context, s Scope, a application, tok string, v AccountStatus) error {
	switch a.Kind {
	case "combined":
		if a.ProcedureID == "" {
			return ErrConflict
		}
		r, err := svc.wx.QueryAuthAndICP(ctx, tok, a.ProcedureID)
		if err != nil || r.ProcedureStatus == nil || r.ProcedureID != "" && r.ProcedureID != a.ProcedureID {
			return ErrWeChat
		}
		n := *r.ProcedureStatus
		if a.AuthPassed && !slices.Contains([]int{21, 23, 25}, n) || !a.AuthPassed && n != 18 {
			return ErrConflict
		}
	case "icp":
		if v.Status == nil || *v.Status != 3 && *v.Status != 5 {
			return ErrConflict
		}
	default:
		if a.TaskID == "" {
			return ErrConflict
		}
		r, err := svc.wx.QueryMiniProgramAuth(ctx, tok, a.TaskID)
		if err != nil || r.ApplyStatus == nil || r.TaskID != "" && r.TaskID != a.TaskID || r.AppID != "" && r.AppID != s.AppID {
			return ErrWeChat
		}
		if *r.ApplyStatus != 3 {
			return ErrConflict
		}
	}
	return nil
}

func validEmail(v string) bool { m, err := mail.ParseAddress(v); return err == nil && m.Address == v }
func validInvoice(inv *wxopen.AuthInvoice, personal bool) bool {
	if inv == nil {
		return true
	}
	var id string
	switch inv.InvoiceType {
	case 1:
		return inv.Electronic == nil && inv.VAT == nil
	case 2:
		if inv.Electronic == nil || inv.VAT != nil {
			return false
		}
		id = inv.Electronic.ID
	case 4:
		if personal || inv.VAT == nil || inv.Electronic != nil || inv.VAT.EnterpriseAddress == "" || inv.VAT.EnterprisePhone == "" {
			return false
		}
		id = inv.VAT.ID
	default:
		return false
	}
	return slices.Contains([]int{15, 17, 18, 20}, len(id)) && strings.TrimSpace(id) == id
}

func hasIdentity(items []wxopen.AuthIdentity, name string) bool {
	for _, item := range items {
		if len(item.NodeList) == 0 && item.Name == name || hasIdentity(item.NodeList, name) {
			return true
		}
	}
	return false
}

func validatePrincipal(person wxopen.FilingPrincipal) error {
	if strings.TrimSpace(person.Name) == "" || !mobileRE.MatchString(person.Mobile) || person.CertificateType <= 0 || strings.TrimSpace(person.CertificateNumber) == "" {
		return invalid("请完整填写两位负责人的资料")
	}
	start, e1 := time.Parse("20060102", person.CertificateValidityDateStart)
	end, e2 := time.Parse("20060102", person.CertificateValidityDateEnd)
	if e1 != nil || start.After(time.Now()) || person.CertificateValidityDateEnd != "长期" && (e2 != nil || !end.After(time.Now().AddDate(0, 3, 0))) {
		return invalid("负责人证件有效期须大于三个月，长期证件请填长期")
	}
	if !validEmail(person.Email) || !mobileRE.MatchString(person.EmergencyContact) {
		return invalid("请核对负责人邮箱和应急联系电话")
	}
	return nil
}

func (svc *Service) validate(ctx context.Context, a application, p permissions, v AccountStatus, tok string) error {
	auth := a.Form.AuthData
	if a.Kind != "icp" {
		personal := *v.PrincipalType == 0
		if personal && auth.CustomerType != 15 || !personal && auth.CustomerType != 1 && auth.CustomerType != 12 {
			return invalid("认证类型与账号主体不一致")
		}
		if !personal && a.Refs["license"] == "" {
			return invalid("请上传主体资质材料")
		}
		if strings.TrimSpace(auth.ContactInfo.Name) == "" || !validEmail(auth.ContactInfo.Email) {
			return invalid("请核对认证联系人姓名和邮箱")
		}
		if !validInvoice(auth.InvoiceInfo, personal) {
			return invalid("请核对发票类型和开票信息")
		}
		if strings.TrimSpace(auth.AccountName) == "" || auth.AccountNameType != 1 && auth.AccountNameType != 2 {
			return invalid("请填写名称并选择命名方式")
		}
		if a.Kind == "auth" && v.Verified != nil && *v.Verified && auth.AccountName == v.Nickname && a.State != "refill" {
			return invalid("已认证的小程序请填写新名称或选择年审")
		}
		if !a.AuthPassed {
			if !p.name {
				return invalid(namePermission)
			}
			check, err := svc.wx.CheckMPName(ctx, tok, auth.AccountName)
			if err != nil || check == nil || check.Hit == nil {
				return ErrWeChat
			}
			if *check.Hit && !a.hasFiles("account_supplemental") {
				return invalid("名称检测命中关键词，请补充命名证明")
			}
		}
		if auth.AuthIdentification != "" {
			if !personal || !a.hasFiles("auth_ident_material") {
				return invalid("个人认证身份需要对应证明材料")
			}
			tree, err := svc.wx.AuthIdentityTree(ctx, tok)
			if err != nil {
				return ErrWeChat
			}
			if !hasIdentity(tree, auth.AuthIdentification) {
				return invalid("请重新选择个人认证身份")
			}
		}
	}
	if !a.hasICP() {
		return nil
	}
	sub, app := a.Form.ICPSubject, a.Form.ICPApplets
	if _, ok := validatedProfile(a.Form, "subject"); !ok || sub.BaseInfo.Name != v.Subject {
		return invalid("请补全主体资料，名称须与微信主体一致")
	}
	for _, person := range []wxopen.FilingPrincipal{sub.PrincipalInfo, app.PrincipalInfo} {
		if err := validatePrincipal(person); err != nil {
			return err
		}
	}
	for _, slot := range []string{"subject_front", "subject_back", "applet_front", "applet_back"} {
		if a.Refs[slot] == "" {
			return invalid("请上传两位负责人的证件正反面")
		}
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(app.BaseInfo.Comment)); n < 20 || n > 200 {
		return invalid("小程序经营和服务内容需填写 20 至 200 字")
	}
	if n := len(app.BaseInfo.ServiceContentTypes); n == 0 || n > 5 {
		return invalid("请选择 1 至 5 项二级服务内容")
	}
	if len(app.BaseInfo.NRLXDetails) == 0 {
		return invalid("请选择前置审批项或以上都不涉及")
	}
	if a.Kind == "icp" && a.State != "refill" && (a.hasFiles("subject_other_materials") || a.hasFiles("applets_other_materials")) {
		return invalid("首次备案不能提交其他附件")
	}
	return svc.validateOptions(ctx, tok, a, v)
}

func (a application) hasFiles(prefix string) bool {
	for slot := range a.Refs {
		if strings.HasPrefix(slot, prefix+":") {
			return true
		}
	}
	return false
}

func option(options []wxopen.FilingOption, code int) wxopen.FilingOption {
	for _, o := range options {
		if o.Type == code {
			return o
		}
	}
	return wxopen.FilingOption{}
}

func combinedCustomerType(name string) int {
	switch name {
	case "个人":
		return 15
	case "企业":
		return 1
	case "个体工商户":
		return 12
	}
	return 0
}

func (svc *Service) validateOptions(ctx context.Context, tok string, a application, v AccountStatus) error {
	sub, app := a.Form.ICPSubject, a.Form.ICPApplets
	subjects, err := svc.wx.ICPSubjectTypes(ctx, tok)
	if err != nil {
		return ErrWeChat
	}
	name := option(subjects, sub.BaseInfo.Type).Name
	personal := name == "个人"
	if name == "" || v.PrincipalType != nil && personal != (*v.PrincipalType == 0) {
		return invalid("单位性质与微信主体不符")
	}
	if a.Kind == "combined" && combinedCustomerType(name) != a.Form.AuthData.CustomerType {
		return invalid("认证主体类型与单位性质不符，请返回主体资料核对")
	}
	if personal {
		if sub.PrincipalInfo.Name != sub.BaseInfo.Name || sub.PrincipalInfo.CertificateNumber != sub.OrganizeInfo.CertificateNumber || sub.PrincipalInfo.CertificateType != sub.OrganizeInfo.CertificateType {
			return invalid("个人主体应与主体负责人一致")
		}
	} else {
		if a.Refs["license"] == "" {
			return invalid("请上传主体证件")
		}
		legal := sub.LegalPersonInfo
		if legal == nil {
			legal = &wxopen.FilingLegalPerson{Name: sub.PrincipalInfo.Name, CertificateNumber: sub.PrincipalInfo.CertificateNumber}
		}
		if legal.Name == "" || legal.CertificateNumber == "" {
			return invalid("请补全法人资料")
		}
		if (legal.Name != sub.PrincipalInfo.Name || legal.CertificateNumber != sub.PrincipalInfo.CertificateNumber) && a.Refs["subject_authorization"] == "" {
			return invalid("请上传主体负责人授权书")
		}
		if (legal.Name != app.PrincipalInfo.Name || legal.CertificateNumber != app.PrincipalInfo.CertificateNumber) && a.Refs["applet_authorization"] == "" {
			return invalid("请上传小程序负责人授权书")
		}
	}
	certs, err := svc.wx.ICPCertificateTypes(ctx, tok)
	if err != nil {
		return ErrWeChat
	}
	for _, c := range []int{sub.PrincipalInfo.CertificateType, app.PrincipalInfo.CertificateType} {
		o := option(certs, c)
		if o.SubjectType == nil || option(subjects, *o.SubjectType).Name != "个人" {
			return invalid("请为负责人选择个人证件类型")
		}
	}
	if o := option(certs, sub.OrganizeInfo.CertificateType); o.SubjectType == nil || *o.SubjectType != sub.BaseInfo.Type {
		return invalid("主体证件类型与单位性质不符")
	}
	districts, err := svc.wx.ICPDistricts(ctx, tok)
	if err != nil {
		return ErrWeChat
	}
	for _, code := range []string{sub.BaseInfo.Province, sub.BaseInfo.City, sub.BaseInfo.District} {
		i := slices.IndexFunc(districts, func(d wxopen.FilingDistrict) bool { return strconv.Itoa(d.Code) == code })
		if i < 0 {
			return invalid("请核对备案省、市和区县")
		}
		districts = districts[i].SubList
	}
	services, err := svc.wx.ICPServiceContentTypes(ctx, tok)
	if err != nil {
		return ErrWeChat
	}
	for _, code := range app.BaseInfo.ServiceContentTypes {
		if o := option(services, code); o.ParentType == nil || *o.ParentType == 0 {
			return invalid("请选择二级服务内容")
		}
	}
	approvals, err := svc.wx.ICPApprovalTypes(ctx, tok)
	if err != nil {
		return ErrWeChat
	}
	seen := map[int]bool{}
	for i, item := range app.BaseInfo.NRLXDetails {
		label := option(approvals, item.Type).Name
		if label == "" || seen[item.Type] {
			return invalid("前置审批类型无效或重复")
		}
		seen[item.Type] = true
		hasFile := a.Refs["approval:"+strconv.Itoa(i)] != ""
		if label == "以上都不涉及" {
			if len(seen) != 1 || len(app.BaseInfo.NRLXDetails) > 1 || item.Code != "" || hasFile {
				return invalid("请核对前置审批项")
			}
		} else if !hasFile || item.Code == "" {
			return invalid("请填写审批号并上传审批文件")
		}
	}
	return nil
}

func (svc *Service) materials(ctx context.Context, s Scope, a *application, tok string) (wxopen.CombinedData, error) {
	d := a.Form
	d.ICPSubject.BaseInfo.RecordNumber = ""
	d.ICPApplets.BaseInfo.RecordNumber, d.ICPApplets.BaseInfo.Name = "", ""
	d.ICPApplets.BaseInfo.NRLXDetails = slices.Clone(d.ICPApplets.BaseInfo.NRLXDetails)
	if a.Media == nil {
		a.Media = map[string]string{}
	}
	for _, slot := range slices.Sorted(maps.Keys(a.Refs)) {
		if profileCategory(slot) != "" {
			continue
		}
		purpose, err := filePurpose(slot, true)
		if err != nil {
			return d, err
		}
		auth := purpose == "account_supplemental" || purpose == "qualification_other" || purpose == "auth_ident_material"
		if a.Kind == "icp" && auth || !a.hasICP() && !auth && purpose != "license" {
			return d, ErrMaterial
		}
		id := a.Media[slot]
		if id == "" {
			f, body, err := svc.ReadMaterial(ctx, s, a.ID, slot)
			if err != nil {
				return d, err
			}
			err = svc.canSend(ctx, s, a)
			if err == nil {
				if !a.hasICP() {
					id, err = svc.wx.UploadAuthMaterial(ctx, tok, f.Name, body)
				} else if f.ContentType == "image/gif" {
					err = ErrMaterial
				} else {
					id, err = svc.wx.UploadICPMedia(ctx, tok, f.Name, mediaField(purpose, &d), body)
				}
			}
			closeErr := body.Close()
			if err != nil || closeErr != nil || id == "" {
				return d, ErrMaterial
			}
			a.Media[slot] = id
		}
		if err = attach(&d, slot, purpose, id, a.Kind); err != nil {
			return d, err
		}
	}
	return d, nil
}

func mediaField(purpose string, d *wxopen.CombinedData) wxopen.FilingMedia {
	m := wxopen.FilingMedia{Type: "image", OrderField: "icp_materials." + purpose}
	switch purpose {
	case "license":
		m.OrderField = "icp_subject.organize_info.certificate_photo"
		m.CertificateType = &d.ICPSubject.OrganizeInfo.CertificateType
	case "subject_front", "subject_back", "applet_front", "applet_back", "subject_authorization", "applet_authorization":
		role, side, _ := strings.Cut(purpose, "_")
		field := "certificate_photo_" + side
		prefix := "icp_subject"
		cert := &d.ICPSubject.PrincipalInfo.CertificateType
		if role == "applet" {
			prefix = "icp_applets"
			cert = &d.ICPApplets.PrincipalInfo.CertificateType
		}
		if side == "authorization" {
			field = "authorization_letter"
		} else {
			m.CertificateType = cert
		}
		m.OrderField = prefix + ".principal_info." + field
	case "approval":
		m.OrderField = "icp_applets.base_info.nrlx_details"
	case "holding_photo":
		m.OrderField = "icp_materials.holding_certificate_photo"
	case "residence_permit":
		m.OrderField = "icp_subject.personal_info.residence_permit"
	case "promise_video":
		m.Type = "video"
	case "account_supplemental", "qualification_other", "auth_ident_material":
		m.OrderField = "auth_data." + purpose
	}
	return m
}

func attach(d *wxopen.CombinedData, slot, purpose, id, kind string) error {
	sub, app, extra, auth := &d.ICPSubject, &d.ICPApplets, &d.ICPMaterials, &d.AuthData
	switch purpose {
	case "license":
		if kind != "icp" {
			auth.Qualification = id
		}
		if kind == "combined" || kind == "icp" {
			sub.OrganizeInfo.CertificatePhoto = id
		}
	case "account_supplemental":
		auth.AccountSupplemental = append(auth.AccountSupplemental, id)
	case "qualification_other":
		auth.QualificationOther = append(auth.QualificationOther, id)
	case "auth_ident_material":
		auth.AuthIdentMaterial = append(auth.AuthIdentMaterial, id)
	case "subject_front":
		sub.PrincipalInfo.CertificatePhotoFront = id
	case "subject_back":
		sub.PrincipalInfo.CertificatePhotoBack = id
	case "subject_authorization":
		sub.PrincipalInfo.AuthorizationLetter = id
	case "applet_front":
		app.PrincipalInfo.CertificatePhotoFront = id
	case "applet_back":
		app.PrincipalInfo.CertificatePhotoBack = id
	case "applet_authorization":
		app.PrincipalInfo.AuthorizationLetter = id
	case "residence_permit":
		sub.PersonalInfo = &wxopen.FilingPersonalInfo{ResidencePermit: id}
	case "approval":
		i, err := strconv.Atoi(strings.TrimPrefix(slot, "approval:"))
		if err != nil || i < 0 || i >= len(app.BaseInfo.NRLXDetails) {
			return ErrMaterial
		}
		app.BaseInfo.NRLXDetails[i].Media = id
	case "holding_photo":
		extra.HoldingCertificatePhoto = []string{id}
	case "promise_video":
		extra.PromiseVideo = []string{id}
	case "commitment_letter":
		extra.CommitmentLetter = []string{id}
	case "business_name_change_letter":
		extra.BusinessNameChangeLetter = []string{id}
	case "party_building_confirmation_letter":
		extra.PartyBuildingConfirmationLetter = []string{id}
	case "authenticity_responsibility_letter":
		extra.AuthenticityResponsibilityLetter = []string{id}
	case "authenticity_commitment_letter":
		extra.AuthenticityCommitmentLetter = []string{id}
	case "website_construction_proposal":
		extra.WebsiteConstructionProposal = []string{id}
	case "subject_other_materials":
		extra.SubjectOtherMaterials = append(extra.SubjectOtherMaterials, id)
	case "applets_other_materials":
		extra.AppletsOtherMaterials = append(extra.AppletsOtherMaterials, id)
	default:
		return ErrMaterial
	}
	return nil
}
