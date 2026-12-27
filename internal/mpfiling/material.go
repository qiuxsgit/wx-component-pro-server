package mpfiling

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/filestorage"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

var (
	ErrCleanup         = errors.New("资料已停用，原件待清理")
	ErrSending         = errors.New("关联申请正在发送材料，请稍后再删除")
	ErrCleanupDeferred = fmt.Errorf("%w，%w", ErrCleanup, filestorage.ErrUploadActive)
)

type MaterialLibrary struct {
	*Repository
	files func(context.Context) (*filestorage.Service, error)
}

func NewMaterialLibrary(r *Repository, files func(context.Context) (*filestorage.Service, error)) *MaterialLibrary {
	return &MaterialLibrary{r, files}
}

type MaterialInput struct {
	ID       string              `json:"id"`
	Revision int64               `json:"revision"`
	Slot     string              `json:"slot"`
	Form     wxopen.CombinedData `json:"form"`
	filestorage.Request
	filestorage.Receipt
}

type MaterialFilter struct {
	Category, Purpose, Query, SubjectID, PersonID string
	Page, PageSize                                int
}

type Material struct {
	ID                  string               `json:"id"`
	Category            string               `json:"category"`
	Purpose             string               `json:"purpose"`
	State               string               `json:"state"`
	Name                string               `json:"name"`
	UpdatedAt           time.Time            `json:"updated_at"`
	Form                *wxopen.CombinedData `json:"form,omitempty"`
	ContentType         string               `json:"content_type,omitempty"`
	Size                int64                `json:"size,omitempty"`
	URL                 string               `json:"url,omitempty"`
	Bound               bool                 `json:"bound,omitempty"`
	Revision            int64                `json:"revision,omitempty"`
	Applications        []string             `json:"applications,omitempty"`
	Hidden              int                  `json:"hidden,omitempty"`
	fileID              int64
	subjectID, personID string
}

type document struct {
	filestorage.Request
	SubjectID, PersonID string
}

func materialDir(s Scope, purpose string) string {
	return fmt.Sprintf("wxcp-mp-filing/%d/%s", s.TenantID, purpose)
}

// 单值不带序号。多值在资料库只存用途，申请引用统一使用从 0 开始的十进制序号。
func filePurpose(slot string, application bool) (string, error) {
	purpose, index, indexed := strings.Cut(slot, ":")
	multiple := false
	switch purpose {
	case "approval", "account_supplemental", "qualification_other", "auth_ident_material", "subject_other_materials", "applets_other_materials":
		multiple = true
	case "license", "subject_front", "subject_back", "subject_authorization", "applet_front", "applet_back", "applet_authorization",
		"holding_photo", "promise_video", "residence_permit", "commitment_letter", "business_name_change_letter", "party_building_confirmation_letter",
		"authenticity_responsibility_letter", "authenticity_commitment_letter", "website_construction_proposal":
	default:
		return "", ErrMaterial
	}
	if indexed != (application && multiple) {
		return "", ErrMaterial
	}
	if indexed {
		num, err := strconv.Atoi(index)
		if err != nil || num < 0 || strconv.Itoa(num) != index {
			return "", ErrMaterial
		}
		if purpose != "approval" && purpose != "account_supplemental" && num >= 10 {
			return "", ErrMaterial
		}
	}
	return purpose, nil
}

func uploadScope(s Scope, in MaterialInput) (filestorage.Scope, error) {
	purpose, err := filePurpose(in.Slot, s.AppID != "")
	if err != nil {
		return filestorage.Scope{}, err
	}
	scope := filestorage.Scope{PrivateName: true, Dir: materialDir(s, purpose), MaxBytes: 2 << 20, Formats: []string{"jpeg", "png"}}
	switch purpose {
	case "promise_video":
		// 微信未规定统一视频上限，提交按已核实的文件大小流式传输。
		scope.MaxBytes, scope.Formats = math.MaxInt64, []string{"video/mp4"}
	case "auth_ident_material", "qualification_other", "account_supplemental":
		scope.Formats = append(scope.Formats, "gif")
	}
	scope.Owner = fmt.Sprintf("filing:%d:%t:%d:%d:%s:%s:%s:%d:%s", s.TenantID, s.Platform, s.Actor, s.SessionVersion, s.AppID, s.Ownership, in.ID, in.Revision, in.Slot)
	return scope, nil
}

// 工作空间独立上传需查看权；申请内直传只需该账号的办理权。
func (l *MaterialLibrary) uploadAccess(ctx context.Context, s Scope, in MaterialInput, prepare bool) (filestorage.Scope, error) {
	if s.AppID == "" {
		if !s.View || in.ID != "" || in.Revision != 0 {
			return filestorage.Scope{}, ErrScope
		}
		current, err := l.ScopeFor(ctx, s)
		if err != nil {
			return filestorage.Scope{}, err
		}
		if !current.View {
			return filestorage.Scope{}, ErrScope
		}
	} else {
		_, err := l.withDraft(ctx, s, "", func(tx *sql.Tx, a *application) error {
			if strconv.FormatInt(a.ID, 10) != in.ID || prepare && (!a.editable() || a.Revision != in.Revision) {
				return ErrConflict
			}
			return nil
		})
		if err != nil {
			return filestorage.Scope{}, err
		}
	}
	return uploadScope(s, in)
}

func (l *MaterialLibrary) PrepareMaterial(ctx context.Context, s Scope, in MaterialInput) (filestorage.Form, error) {
	scope, err := l.uploadAccess(ctx, s, in, true)
	if err != nil {
		return filestorage.Form{}, err
	}
	files, err := l.files(ctx)
	if err != nil {
		return filestorage.Form{}, err
	}
	return files.Prepare(ctx, scope, in.Request)
}

// 入库和关联分开提交。另一个标签页更新申请后，入库结果仍可在资料库找到。
func (l *MaterialLibrary) BindMaterial(ctx context.Context, s Scope, in MaterialInput) (Material, error) {
	scope, err := l.uploadAccess(ctx, s, in, false)
	if err != nil {
		return Material{}, err
	}
	files, err := l.files(ctx)
	if err != nil {
		return Material{}, err
	}
	f, err := files.Confirm(ctx, scope, in.Receipt)
	if err != nil {
		return Material{}, err
	}
	if !files.Bound(ctx, scope, in.Ticket, f.ID) {
		return Material{}, ErrMaterial
	}
	purpose, _, _ := strings.Cut(in.Slot, ":")
	m := Material{Category: "file", Purpose: purpose, State: "active", Name: f.Name, ContentType: f.ContentType, Size: f.Size, fileID: f.ID}
	store := func(tx *sql.Tx, a *application) error {
		info := document{Request: filestorage.Request{Name: f.Name, ContentType: f.ContentType, Size: f.Size}}
		if a != nil && strconv.FormatInt(a.ID, 10) != in.ID {
			return ErrConflict
		}
		if a != nil && a.Revision == in.Revision {
			info.SubjectID = a.Refs["subject"]
			if strings.HasPrefix(purpose, "subject_") {
				info.PersonID = a.Refs["subject_principal"]
			}
			if strings.HasPrefix(purpose, "applet_") || purpose == "holding_photo" {
				info.PersonID = a.Refs["applet_principal"]
			}
		}
		if err := l.insertMaterial(ctx, tx, s, &m, info); err != nil && !database.IsDuplicateKey(err, "uk_filing_file") {
			return err
		}
		err := tx.QueryRowContext(ctx, "SELECT id,updated_at FROM mp_filing_material WHERE tenant_id=? AND category='file' AND file_id=? AND purpose=? AND state='active'", s.TenantID, f.ID, purpose).Scan(&m.ID, &m.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMaterial
		}
		return err
	}
	if s.AppID == "" {
		err = l.libraryWrite(ctx, s, func(tx *sql.Tx) error { return store(tx, nil) })
		return m, err
	}
	if _, err = l.withDraft(ctx, s, "", store); err != nil {
		return Material{}, err
	}
	a, err := l.withDraft(ctx, s, "", func(tx *sql.Tx, a *application) error {
		if strconv.FormatInt(a.ID, 10) != in.ID || !a.editable() {
			return ErrConflict
		}
		if a.Refs[in.Slot] == m.ID && a.Revision == in.Revision+1 {
			return nil
		}
		if a.Revision != in.Revision {
			return ErrConflict
		}
		if err := l.lockMaterials(ctx, tx, s, a, map[string]string{in.Slot: m.ID}); err != nil {
			return err
		}
		return l.save(ctx, tx, s, a)
	})
	if !s.View {
		m = Material{Category: "file", Purpose: purpose}
	}
	if err == nil {
		m.Bound, m.Revision = true, a.Revision
	}
	return m, err
}

func (l *MaterialLibrary) libraryWrite(ctx context.Context, s Scope, fn func(*sql.Tx) error) error {
	tx, err := l.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	current, _, _, err := lockScope(ctx, tx, s)
	if err != nil {
		return err
	}
	if s.AppID != "" || !s.View || !current.View {
		return ErrScope
	}
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (l *MaterialLibrary) insertMaterial(ctx context.Context, tx *sql.Tx, s Scope, m *Material, v any) error {
	enc, err := l.seal(v)
	if err != nil {
		return err
	}
	return l.ids.Insert(ctx, "mp_filing_material", func(id int64) error {
		m.ID = strconv.FormatInt(id, 10)
		m.UpdatedAt = time.Now().Truncate(time.Microsecond)
		_, e := tx.ExecContext(ctx, `INSERT INTO mp_filing_material(id,tenant_id,category,purpose,file_id,content_enc,actor_id,platform,updated_at)
 VALUES(?,?,?,?,NULLIF(?,0),?,?,?,?)`, id, s.TenantID, m.Category, m.Purpose, m.fileID, enc, s.Actor, s.Platform, m.UpdatedAt)
		return e
	})
}

func (l *MaterialLibrary) AddMaterial(ctx context.Context, s Scope, in MaterialInput) (Material, error) {
	var a application
	if err := a.edit(in.Form); err != nil {
		return Material{}, err
	}
	profile, ok := validatedProfile(a.Form, in.Slot)
	if !ok {
		return Material{}, ErrInvalidDraft
	}
	m := Material{Category: profileCategory(in.Slot), Purpose: in.Slot, State: "active", Name: profileName(profile, in.Slot)}
	err := l.libraryWrite(ctx, s, func(tx *sql.Tx) error { return l.insertMaterial(ctx, tx, s, &m, profile) })
	return m, err
}

func profileName(f wxopen.CombinedData, slot string) string {
	switch slot {
	case "subject":
		return f.ICPSubject.BaseInfo.Name
	case "subject_principal":
		return f.ICPSubject.PrincipalInfo.Name
	case "applet_principal":
		return f.ICPApplets.PrincipalInfo.Name
	case "contact":
		return f.AuthData.ContactInfo.Name
	case "legal_person":
		if f.ICPSubject.LegalPersonInfo != nil {
			return f.ICPSubject.LegalPersonInfo.Name
		}
	}
	return ""
}

const materialColumns = "id,category,purpose,state,updated_at,COALESCE(file_id,0),COALESCE(content_enc,'')"

func (l *MaterialLibrary) scanMaterial(row interface{ Scan(...any) error }) (Material, error) {
	var m Material
	var enc string
	err := row.Scan(&m.ID, &m.Category, &m.Purpose, &m.State, &m.UpdatedAt, &m.fileID, &enc)
	if errors.Is(err, sql.ErrNoRows) {
		return Material{}, ErrMaterial
	}
	if err != nil || m.State != "active" {
		return m, err
	}
	if m.Category == "file" {
		var info document
		err = l.open(enc, &info)
		m.Name, m.Size, m.ContentType = info.Name, info.Size, info.ContentType
		m.subjectID, m.personID = info.SubjectID, info.PersonID
	} else {
		var p wxopen.CombinedData
		err = l.open(enc, &p)
		m.Name = profileName(p, m.Purpose)
		for _, v := range secrets(&p) {
			*v = mask(*v)
		}
		m.Form = &p
	}
	return m, err
}

func (l *MaterialLibrary) canView(ctx context.Context, s Scope) error {
	if !s.View {
		return ErrScope
	}
	current, err := l.ScopeFor(ctx, s)
	if err != nil {
		return err
	}
	if !current.View || s.AppID != "" && s.Ownership != current.Ownership {
		return ErrScope
	}
	return nil
}

func (l *MaterialLibrary) ListMaterials(ctx context.Context, s Scope, f MaterialFilter) ([]Material, int, error) {
	if err := l.canView(ctx, s); err != nil {
		return nil, 0, err
	}
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize < 1 || f.PageSize > 100 {
		f.PageSize = 20
	}
	query := `SELECT ` + materialColumns + ` FROM mp_filing_material WHERE tenant_id=? AND state<>'deleted'`
	args := []any{s.TenantID}
	if f.Category != "" {
		query += " AND category=?"
		args = append(args, f.Category)
	}
	if f.Purpose != "" {
		if isPrincipal(f.Purpose) {
			query += " AND purpose IN ('applet_principal','subject_principal')"
		} else {
			query += " AND purpose=?"
			args = append(args, f.Purpose)
		}
	}
	rows, err := l.db.QueryContext(ctx, query+" ORDER BY updated_at DESC,id DESC", args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err below
	items := make([]Material, 0)
	total := 0
	filter := strings.ToLower(strings.TrimSpace(f.Query))
	for rows.Next() {
		m, err := l.scanMaterial(rows)
		if err != nil {
			return nil, 0, err
		}
		if !strings.Contains(strings.ToLower(m.Name+" "+m.Purpose), filter) || f.SubjectID != "" && m.subjectID != f.SubjectID || f.PersonID != "" && m.personID != f.PersonID {
			continue
		}
		if total/f.PageSize == f.Page-1 {
			m.Form = nil
			items = append(items, m)
		}
		total++
	}
	return items, total, rows.Err()
}

const referencesSQL = `SELECT id,active_appid,ownership FROM mp_filing_application
 WHERE tenant_id=? AND active_appid IS NOT NULL AND JSON_SEARCH(material_refs,'one',?) IS NOT NULL ORDER BY id`

type reference struct {
	id             int64
	app, ownership string
}

func materialRefs(rows *sql.Rows, err error) ([]reference, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err below
	var refs []reference
	for rows.Next() {
		var v reference
		if err = rows.Scan(&v.id, &v.app, &v.ownership); err != nil {
			return nil, err
		}
		refs = append(refs, v)
	}
	return refs, rows.Err()
}

func (l *MaterialLibrary) MaterialImpact(ctx context.Context, s Scope, id int64) (Material, error) {
	if err := l.canView(ctx, s); err != nil {
		return Material{}, err
	}
	m, err := l.scanMaterial(l.db.QueryRowContext(ctx, "SELECT "+materialColumns+" FROM mp_filing_material WHERE tenant_id=? AND id=? AND state<>'deleted'", s.TenantID, id))
	if err != nil {
		return Material{}, err
	}
	if s.Delete && !s.Platform {
		refs, err := materialRefs(l.db.QueryContext(ctx, referencesSQL, s.TenantID, m.ID))
		if err != nil {
			return Material{}, err
		}
		for _, v := range refs {
			target := s
			target.AppID = v.app
			current, e := l.ScopeFor(ctx, target)
			if e != nil && !errors.Is(e, ErrScope) {
				return Material{}, e
			}
			if e == nil && current.Ownership == v.ownership {
				m.Applications = append(m.Applications, v.app)
			} else {
				m.Hidden++
			}
		}
	}
	return m, nil
}

func (l *MaterialLibrary) GetMaterial(ctx context.Context, s Scope, id int64) (Material, error) {
	m, err := l.MaterialImpact(ctx, s, id)
	if err != nil {
		return Material{}, err
	}
	if m.fileID > 0 && m.State == "active" {
		files, err := l.files(ctx)
		if err != nil {
			return Material{}, err
		}
		addr, err := files.URL(ctx, m.fileID, materialDir(s, m.Purpose), filestorage.Preview)
		if err != nil {
			return Material{}, err
		}
		if err = l.canView(ctx, s); err != nil {
			return Material{}, err
		}
		var active bool
		if err = l.db.QueryRowContext(ctx, "SELECT state='active' FROM mp_filing_material WHERE tenant_id=? AND id=?", s.TenantID, id).Scan(&active); err != nil {
			return Material{}, err
		}
		if !active {
			return Material{}, ErrMaterial
		}
		m.URL = addr
		slog.InfoContext(ctx, "mp_filing_material.preview", "actor", s.Actor, "platform", s.Platform, "material", id)
	}
	return m, nil
}

// ReadMaterial 仅开放给已经登记发送占用的申请。调用方在微信上传返回后关闭原件。
func (l *MaterialLibrary) ReadMaterial(ctx context.Context, s Scope, applicationID int64, slot string) (filestorage.File, io.ReadCloser, error) {
	var m Material
	_, err := l.withDraft(ctx, s, "", func(tx *sql.Tx, a *application) error {
		if !a.Sending || a.ID != applicationID || a.Refs[slot] == "" {
			return ErrConflict
		}
		var err error
		m, err = l.scanMaterial(tx.QueryRowContext(ctx, "SELECT "+materialColumns+" FROM mp_filing_material WHERE tenant_id=? AND id=? AND category='file' AND state='active'", s.TenantID, a.Refs[slot]))
		return err
	})
	if err != nil {
		return filestorage.File{}, nil, err
	}
	scope, err := uploadScope(s, MaterialInput{Slot: slot})
	if err != nil || scope.Dir != materialDir(s, m.Purpose) || m.Size <= 0 || m.Size > scope.MaxBytes {
		return filestorage.File{}, nil, ErrMaterial
	}
	files, err := l.files(ctx)
	if err != nil {
		return filestorage.File{}, nil, err
	}
	body, err := files.OpenForWeChat(ctx, m.fileID, scope.Dir, m.Size)
	if err != nil {
		return filestorage.File{}, nil, err
	}
	// 微信 multipart 文件名使用已核实的类型，不转发客户端文件名。
	_, ext, _ := strings.Cut(m.ContentType, "/")
	return filestorage.File{ID: m.fileID, Name: m.Purpose + "." + ext, ContentType: m.ContentType, Size: m.Size}, body, nil
}

// 锁工作空间阻止新增引用，再按授权方、申请、资料的顺序检查所有引用。
// 只要任一申请正在发送就回滚，网络读取和删除均在事务之外。
func (l *MaterialLibrary) detach(ctx context.Context, s Scope, id int64) (Material, error) {
	if s.Platform || !s.View || !s.Delete || s.AppID != "" {
		return Material{}, ErrScope
	}
	tx, err := l.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Material{}, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	var locked int64
	if err = tx.QueryRowContext(ctx, "SELECT id FROM tenant WHERE id=? FOR UPDATE", s.TenantID).Scan(&locked); err != nil {
		return Material{}, scopeError(err)
	}
	current, _, _, err := lockScope(ctx, tx, s)
	if err != nil {
		return Material{}, err
	}
	if !current.Delete {
		return Material{}, ErrScope
	}
	ref := strconv.FormatInt(id, 10)
	refs, err := materialRefs(tx.QueryContext(ctx, referencesSQL, s.TenantID, ref))
	if err != nil {
		return Material{}, err
	}
	for _, v := range refs {
		if err = tx.QueryRowContext(ctx, "SELECT id FROM authorizer WHERE appid=? FOR UPDATE", v.app).Scan(&locked); err != nil {
			return Material{}, err
		}
	}
	for _, v := range refs {
		a, err := l.scanApplication(tx.QueryRowContext(ctx, "SELECT "+applicationColumns+" FROM mp_filing_application WHERE id=? AND active_appid=? AND ownership=? FOR UPDATE", v.id, v.app, v.ownership))
		if err != nil {
			return Material{}, err
		}
		if a.Sending {
			return Material{}, ErrSending
		}
		for slot, bound := range a.Refs {
			if bound == ref {
				a.removeSlot(slot)
			}
		}
		target := s
		target.AppID, target.Ownership = v.app, v.ownership
		if err = l.save(ctx, tx, target, &a); err != nil {
			return Material{}, err
		}
	}
	var m Material
	err = tx.QueryRowContext(ctx, "SELECT COALESCE(file_id,0),purpose FROM mp_filing_material WHERE id=? AND tenant_id=? AND state<>'deleted' FOR UPDATE", id, s.TenantID).Scan(&m.fileID, &m.Purpose)
	if errors.Is(err, sql.ErrNoRows) {
		return Material{}, ErrMaterial
	}
	if err != nil {
		return Material{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE mp_filing_material SET content_enc=NULL,state=IF(file_id IS NULL,'deleted','deleting'),updated_at=NOW(6) WHERE id=? AND tenant_id=?`, id, s.TenantID)
	if err != nil {
		return Material{}, err
	}
	return m, tx.Commit()
}

func (l *MaterialLibrary) DeleteMaterial(ctx context.Context, s Scope, id int64) error {
	m, err := l.detach(ctx, s, id)
	if err != nil || m.fileID == 0 {
		return err
	}
	files, err := l.files(ctx)
	if err != nil {
		return ErrCleanup
	}
	err = files.Delete(ctx, m.fileID, materialDir(s, m.Purpose))
	if errors.Is(err, filestorage.ErrUploadActive) {
		return ErrCleanupDeferred
	}
	if err != nil {
		return ErrCleanup
	}
	_, err = l.db.ExecContext(ctx, `UPDATE mp_filing_material SET state='deleted',updated_at=NOW(6) WHERE id=? AND tenant_id=? AND state='deleting'`, id, s.TenantID)
	if err != nil {
		return ErrCleanup
	}
	return nil
}
