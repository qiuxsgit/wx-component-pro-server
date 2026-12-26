package wxopen

// AuthData 的 QualificationOther 和 AuthIdentMaterial 各最多十张。
type AuthData struct {
	CustomerType        int          `json:"customer_type"`
	TaskID              string       `json:"taskid,omitempty"`
	ContactInfo         AuthContact  `json:"contact_info"`
	InvoiceInfo         *AuthInvoice `json:"invoice_info,omitempty"`
	Qualification       string       `json:"qualification,omitempty"`
	QualificationOther  []string     `json:"qualification_other,omitempty"`
	AccountName         string       `json:"account_name"`
	AccountNameType     int          `json:"account_name_type"`
	AccountSupplemental []string     `json:"account_supplemental,omitempty"`
	PayType             int          `json:"pay_type"`
	AuthIdentification  string       `json:"auth_identification,omitempty"`
	AuthIdentMaterial   []string     `json:"auth_ident_material,omitempty"`
	ThirdPartyPhone     string       `json:"third_party_phone"`
}

type FilingSubject struct {
	BaseInfo        FilingSubjectBase   `json:"base_info"`
	PersonalInfo    *FilingPersonalInfo `json:"personal_info,omitempty"`
	OrganizeInfo    FilingOrganization  `json:"organize_info"`
	PrincipalInfo   FilingPrincipal     `json:"principal_info"`
	LegalPersonInfo *FilingLegalPerson  `json:"legal_person_info,omitempty"`
}

type FilingApplet struct {
	BaseInfo      FilingAppletBase `json:"base_info"`
	PrincipalInfo FilingPrincipal  `json:"principal_info"`
}

// FilingMaterials 各字段最多一份；两类 OtherMaterials 最多十份。
type FilingMaterials struct {
	CommitmentLetter                 []string `json:"commitment_letter,omitempty"`
	BusinessNameChangeLetter         []string `json:"business_name_change_letter,omitempty"`
	PartyBuildingConfirmationLetter  []string `json:"party_building_confirmation_letter,omitempty"`
	PromiseVideo                     []string `json:"promise_video,omitempty"`
	AuthenticityResponsibilityLetter []string `json:"authenticity_responsibility_letter,omitempty"`
	AuthenticityCommitmentLetter     []string `json:"authenticity_commitment_letter,omitempty"`
	WebsiteConstructionProposal      []string `json:"website_construction_proposal,omitempty"`
	SubjectOtherMaterials            []string `json:"subject_other_materials,omitempty"`
	AppletsOtherMaterials            []string `json:"applets_other_materials,omitempty"`
	HoldingCertificatePhoto          []string `json:"holding_certificate_photo,omitempty"`
}

type AuthContact struct {
	Name   string `json:"name"`
	Email  string `json:"email"`
	Mobile string `json:"mobile,omitempty"`
}

type AuthInvoice struct {
	InvoiceType int                    `json:"invoice_type"`
	Electronic  *AuthElectronicInvoice `json:"electronic,omitempty"`
	VAT         *AuthVATInvoice        `json:"vat,omitempty"`
}

type AuthElectronicInvoice struct {
	ID   string `json:"id"`
	Desc string `json:"desc,omitempty"`
}

type AuthVATInvoice struct {
	EnterprisePhone   string `json:"enterprise_phone"`
	ID                string `json:"id"`
	EnterpriseAddress string `json:"enterprise_address"`
	BankName          string `json:"bank_name,omitempty"`
	BankAccount       string `json:"bank_account,omitempty"`
	Desc              string `json:"desc,omitempty"`
}

type FilingSubjectBase struct {
	Type         int    `json:"type"`
	Name         string `json:"name"`
	Province     string `json:"province"`
	City         string `json:"city"`
	District     string `json:"district"`
	Address      string `json:"address"`
	Comment      string `json:"comment,omitempty"`
	RecordNumber string `json:"record_number,omitempty"`
}

type FilingPersonalInfo struct {
	ResidencePermit string `json:"residence_permit,omitempty"`
}

type FilingOrganization struct {
	CertificateType    int    `json:"certificate_type"`
	CertificateNumber  string `json:"certificate_number"`
	CertificateAddress string `json:"certificate_address"`
	CertificatePhoto   string `json:"certificate_photo,omitempty"`
}

type FilingPrincipal struct {
	Name                         string `json:"name"`
	Mobile                       string `json:"mobile"`
	Email                        string `json:"email"`
	EmergencyContact             string `json:"emergency_contact"`
	CertificateType              int    `json:"certificate_type"`
	CertificateNumber            string `json:"certificate_number"`
	CertificateValidityDateStart string `json:"certificate_validity_date_start"`
	CertificateValidityDateEnd   string `json:"certificate_validity_date_end"`
	CertificatePhotoFront        string `json:"certificate_photo_front"`
	CertificatePhotoBack         string `json:"certificate_photo_back"`
	AuthorizationLetter          string `json:"authorization_letter,omitempty"`
	VerifyTaskID                 string `json:"verify_task_id,omitempty"`
}

type FilingLegalPerson struct {
	Name              string `json:"name"`
	CertificateNumber string `json:"certificate_number"`
}

// FilingAppletBase 的服务内容只能选二级，最多五项。前置审批类型不得重复。
type FilingAppletBase struct {
	AppID               string           `json:"appid,omitempty"`
	Name                string           `json:"name,omitempty"`
	ServiceContentTypes []int            `json:"service_content_types"`
	NRLXDetails         []FilingApproval `json:"nrlx_details"`
	Comment             string           `json:"comment"`
	RecordNumber        string           `json:"record_number,omitempty"`
}

type FilingApproval struct {
	Type  int    `json:"type"`
	Code  string `json:"code,omitempty"`
	Media string `json:"media,omitempty"`
}

type FilingData struct {
	ICPSubject   FilingSubject   `json:"icp_subject"`
	ICPApplets   FilingApplet    `json:"icp_applets"`
	ICPMaterials FilingMaterials `json:"icp_materials"`
}
type CombinedData struct {
	AuthData AuthData `json:"auth_data"`
	FilingData
}
type VerificationResult struct {
	TaskID       string `json:"taskid"`
	AuthURL      string `json:"auth_url"`
	TaskStatus   *int   `json:"task_status,omitempty"`
	ApplyStatus  *int   `json:"apply_status,omitempty"`
	OrderID      *int64 `json:"orderid,omitempty"`
	AppID        string `json:"appid,omitempty"`
	RefillReason string `json:"refill_reason,omitempty"`
	FailReason   string `json:"fail_reason,omitempty"`
}
type FilingHint struct {
	ErrCode  *int   `json:"errcode,omitempty"`
	ErrField string `json:"err_field"`
	ErrMsg   string `json:"errmsg"`
}
type FilingResult struct {
	ErrCode *int         `json:"errcode,omitempty"`
	Hints   []FilingHint `json:"hints,omitempty"`
}

// 微信在 errcode 非零时仍会返回逐字段的 hints。
func (r *FilingResult) setFilingHints(hints []FilingHint) { r.Hints = hints }

type FilingAuditField struct {
	KeyName string `json:"key_name"`
	Error   string `json:"error"`
	Suggest string `json:"suggest"`
}
type FilingAudit struct {
	FilingResult
	AuditData       []FilingAuditField `json:"audit_data,omitempty"`
	SMSVerifyStatus *int               `json:"sms_verify_status,omitempty"`
}
type CombinedResult struct {
	FilingResult
	ProcedureID     string       `json:"procedure_id,omitempty"`
	PayURL          string       `json:"pay_url,omitempty"`
	ProcedureStatus *int         `json:"procedure_status,omitempty"`
	OrderID         *int64       `json:"orderid,omitempty"`
	RefillReason    string       `json:"refill_reason,omitempty"`
	FailReason      string       `json:"fail_reason,omitempty"`
	ICPAudit        *FilingAudit `json:"icp_audit,omitempty"`
}
type FilingEntrance struct {
	FilingAudit
	Status      *int  `json:"status,omitempty"`
	Available   *int  `json:"available,omitempty"`
	IsCanceling *bool `json:"is_canceling,omitempty"`
}
type OnlineFilingOrder struct {
	ICPSubject *FilingSubject `json:"icp_subject,omitempty"`
	ICPApplets FiledApplets   `json:"icp_applets,omitempty"`
}
type FilingVerifyTask struct {
	TaskID              string `json:"task_id,omitempty"`
	VerifyURL           string `json:"verify_url,omitempty"`
	IsFinish            *bool  `json:"is_finish,omitempty"`
	FaceStatus          *int   `json:"face_status,omitempty"`
	AlongWithAuthResult *int   `json:"along_with_auth_result,omitempty"`
}
type FilingOption struct {
	Name        string `json:"name"`
	Type        int    `json:"type"`
	Remark      string `json:"remark,omitempty"`
	SubjectType *int   `json:"subject_type,omitempty"`
	ParentType  *int   `json:"parent_type,omitempty"`
}
type FilingDistrict struct {
	Name    string           `json:"name"`
	Type    int              `json:"type"`
	Code    int              `json:"code"`
	SubList []FilingDistrict `json:"sub_list,omitempty"`
}
type AuthIdentity struct {
	Name     string         `json:"name"`
	NodeID   int            `json:"node_id"`
	NodeList []AuthIdentity `json:"node_list,omitempty"`
	LeafInfo *struct {
		Requirement string `json:"requirement"`
	} `json:"leaf_info,omitempty"`
}
