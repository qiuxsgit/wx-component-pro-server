package mpfiling

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-common/secretbox"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/wxopen"
)

type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
	box *secretbox.Box
}

func NewRepository(db *sql.DB, ids *idgen.Generator, box *secretbox.Box) *Repository {
	return &Repository{db, ids, box}
}

func scopeError(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrScope
	}
	return err
}

// ScopeFor 从会话主体和路由目标查得有效权限。平台按账号反查工作空间。
func (r *Repository) ScopeFor(ctx context.Context, s Scope) (Scope, error) {
	if s.Platform && s.TenantID == 0 && s.AppID != "" {
		if err := r.db.QueryRowContext(ctx, "SELECT tenant_id FROM authorizer WHERE appid=? AND tenant_id IS NOT NULL", s.AppID).Scan(&s.TenantID); err != nil {
			return Scope{}, scopeError(err)
		}
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Scope{}, err
	}
	defer tx.Rollback() //nolint:errcheck // read only
	current, _, _, err := lockScope(ctx, tx, s)
	return current, err
}

// 先按归属变更的顺序锁工作空间、授权方，之后锁申请和资料。库操作只校验工作空间。
func lockScope(ctx context.Context, tx *sql.Tx, s Scope) (Scope, bool, bool, error) {
	var id int64
	var auth, icp bool
	err := tx.QueryRowContext(ctx, "SELECT id FROM tenant WHERE id=? AND status=1 FOR SHARE", s.TenantID).Scan(&id)
	if err != nil {
		return Scope{}, false, false, scopeError(err)
	}
	if s.AppID != "" {
		var bound time.Time
		err = tx.QueryRowContext(ctx, `SELECT tenant_bound_at,COALESCE(JSON_CONTAINS(func_ids,'18'),0),COALESCE(JSON_CONTAINS(func_ids,'156'),0)
 FROM authorizer WHERE appid=? AND CAST(appid AS BINARY)=? AND tenant_id=? AND account_type=2 AND auth_status=1
 AND tenant_bound_at IS NOT NULL AND (unauthorized_at IS NULL OR unauthorized_at<=tenant_bound_at) FOR UPDATE`, s.AppID, s.AppID, s.TenantID).Scan(&bound, &auth, &icp)
		if err != nil {
			return Scope{}, false, false, scopeError(err)
		}
		s.Ownership = strconv.FormatInt(bound.UnixMicro(), 10)
	}
	if s.Platform {
		err = tx.QueryRowContext(ctx, `SELECT id FROM admin_user WHERE id=? AND session_version=? AND status=1 AND role IN ('owner','admin') FOR SHARE`, s.Actor, s.SessionVersion).Scan(&id)
		s.Manage, s.View, s.Delete = true, true, false
	} else {
		var role tenantperm.Role
		err = tx.QueryRowContext(ctx, `SELECT m.role,p.id IS NOT NULL,v.id IS NOT NULL,d.id IS NOT NULL FROM tenant_member m
 JOIN account a ON a.id=m.account_id AND a.status=1 AND a.session_version=?
 LEFT JOIN tenant_role_permission p ON p.tenant_id=m.tenant_id AND p.role=m.role AND p.permission_key=?
 LEFT JOIN tenant_role_permission v ON v.tenant_id=m.tenant_id AND v.role=m.role AND v.permission_key=?
 LEFT JOIN tenant_role_permission d ON d.tenant_id=m.tenant_id AND d.role=m.role AND d.permission_key=?
 WHERE m.tenant_id=? AND m.account_id=? FOR SHARE`, s.SessionVersion, tenantperm.MPFilingManage, tenantperm.MPMaterialView, tenantperm.MPMaterialDelete, s.TenantID, s.Actor).Scan(&role, &s.Manage, &s.View, &s.Delete)
		if err == nil {
			switch role {
			case tenantperm.RoleOwner:
				s.Manage, s.View, s.Delete = true, true, true
			case tenantperm.RoleAdmin:
				s.Delete = s.Delete && s.View
			case tenantperm.RoleUser:
				s.Delete = false
				if s.AppID != "" {
					err = tx.QueryRowContext(ctx, "SELECT id FROM member_authorizer WHERE tenant_id=? AND account_id=? AND authorizer_appid=? FOR SHARE", s.TenantID, s.Actor, s.AppID).Scan(&id)
				}
			default:
				err = ErrScope
			}
		}
	}
	if err != nil {
		return Scope{}, false, false, scopeError(err)
	}
	return s, auth, icp, nil
}

func (r *Repository) seal(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return r.box.Seal(string(raw))
}

func (r *Repository) open(cipher string, dst any) error {
	raw, err := r.box.Open(cipher)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), dst)
}

const applicationColumns = `id,revision,kind,state,step,material_refs,snapshot_enc,task_id,verify_task_id,procedure_id,order_id,reason,updated_by,updated_at,sending`

func (r *Repository) scanApplication(row *sql.Row) (application, error) {
	var a application
	var refs []byte
	var cipher sql.NullString
	err := row.Scan(&a.ID, &a.Revision, &a.Kind, &a.State, &a.Step, &refs, &cipher, &a.TaskID, &a.VerifyTaskID, &a.ProcedureID, &a.OrderID, &a.Reason, &a.UpdatedBy, &a.UpdatedAt, &a.Sending)
	if err != nil {
		return a, err
	}
	if len(refs) > 0 {
		if err = json.Unmarshal(refs, &a.Refs); err != nil {
			return a, err
		}
	}
	if a.Refs == nil {
		a.Refs = map[string]string{}
	}
	if cipher.Valid {
		err = r.open(cipher.String, &a.snapshot)
	}
	return a, err
}

// withDraft 仅在事务内调用 fn，不在这里请求微信。成功修改总会提高版本。
func (r *Repository) withDraft(ctx context.Context, s Scope, kind string, fn func(*sql.Tx, *application) error) (application, error) {
	var a application
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return a, err
	}
	defer tx.Rollback() //nolint:errcheck // no effect after commit
	current, auth, icp, err := lockScope(ctx, tx, s)
	if err != nil {
		return a, err
	}
	if s.AppID == "" || !s.Manage || !current.Manage || current.Ownership != s.Ownership || (s.View && !current.View) {
		return a, ErrScope
	}
	a, err = r.scanApplication(tx.QueryRowContext(ctx, `SELECT `+applicationColumns+` FROM mp_filing_application WHERE active_appid=? AND tenant_id=? AND ownership=? FOR UPDATE`, s.AppID, s.TenantID, s.Ownership))
	if errors.Is(err, sql.ErrNoRows) && kind != "" {
		a = application{Kind: kind, State: "draft", Refs: map[string]string{}}
	} else if errors.Is(err, sql.ErrNoRows) {
		return a, ErrConflict
	} else if err != nil {
		return a, err
	}
	if !auth && (a.Kind != "icp" || !icp) {
		return a, ErrScope
	}
	if err = fn(tx, &a); err != nil {
		return a, err
	}
	return a, tx.Commit()
}

func (r *Repository) insertDraft(ctx context.Context, tx *sql.Tx, s Scope, a *application) error {
	return r.ids.Insert(ctx, "mp_filing_application", func(id int64) error {
		a.ID = id
		_, err := tx.ExecContext(ctx, `INSERT INTO mp_filing_application (id,tenant_id,appid,ownership,active_appid,kind,revision) VALUES(?,?,?,?,?,?,0)`, id, s.TenantID, s.AppID, s.Ownership, s.AppID, a.Kind)
		return err
	})
}

// 仅整个申请的终态释放账号，二合一的中间结果仍占用。
func (a *application) prepareSave(s Scope) (bool, error) {
	switch a.State {
	case "passed", "failed", "closed", "discarded":
		if a.Sending || (a.State == "closed" && (!s.Platform || strings.TrimSpace(a.Reason) == "")) {
			return false, ErrConflict
		}
		a.snapshot = snapshot{}
		a.Refs = nil
		a.VerifyTaskID = ""
		return true, nil
	}
	return false, nil
}

func (r *Repository) save(ctx context.Context, tx *sql.Tx, s Scope, a *application) error {
	var active, refs, cipher any
	terminal, err := a.prepareSave(s)
	if err != nil {
		return err
	}
	if !terminal {
		active = s.AppID
		refs, err = json.Marshal(a.Refs)
		if err != nil {
			return err
		}
		cipher, err = r.seal(a.snapshot)
		if err != nil {
			return err
		}
	}
	a.UpdatedAt = time.Now().Truncate(time.Microsecond)
	a.UpdatedBy = s.UpdatedBy
	result, err := tx.ExecContext(ctx, `UPDATE mp_filing_application SET active_appid=?,revision=revision+1,state=?,step=?,material_refs=?,snapshot_enc=?,
 task_id=?,verify_task_id=?,procedure_id=?,order_id=?,reason=?,updated_by=?,actor_id=?,platform=?,updated_at=?,sending=?
 WHERE id=? AND tenant_id=? AND active_appid=? AND ownership=? AND revision=?`, active, a.State, a.Step, refs, cipher,
		a.TaskID, a.VerifyTaskID, a.ProcedureID, a.OrderID, a.Reason, a.UpdatedBy, s.Actor, s.Platform, a.UpdatedAt, a.Sending,
		a.ID, s.TenantID, s.AppID, s.Ownership, a.Revision)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	a.Revision++
	return nil
}

// 先锁定全部新旧资料，按 ID 升序处理跨申请共用的原件，之后才修改关联。
func (r *Repository) lockMaterials(ctx context.Context, tx *sql.Tx, s Scope, a *application, reuse map[string]string) error {
	refs := maps.Clone(a.Refs)
	maps.Copy(refs, reuse)
	slots := make(map[int64][]string)
	for slot, ref := range refs {
		id, err := strconv.ParseInt(ref, 10, 64)
		if err != nil || id <= 0 || ref != strconv.FormatInt(id, 10) || slot == "" || len(slot) > 64 {
			return ErrMaterial
		}
		slots[id] = append(slots[id], slot)
	}
	for _, id := range slices.Sorted(maps.Keys(slots)) {
		var category, purpose string
		var content sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT category,purpose,content_enc FROM mp_filing_material WHERE id=? AND tenant_id=? AND state='active' FOR UPDATE`, id, s.TenantID).Scan(&category, &purpose, &content)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMaterial
		}
		if err != nil {
			return err
		}
		for _, slot := range slots[id] {
			if category == "file" {
				key, err := filePurpose(slot, true)
				if err != nil || key != purpose {
					return ErrMaterial
				}
			} else if category != profileCategory(slot) || (slot != purpose && (!isPrincipal(slot) || !isPrincipal(purpose))) {
				return ErrMaterial
			}
			if reuse[slot] == "" || reuse[slot] == a.Refs[slot] {
				continue
			}
			if category != "file" {
				var profile wxopen.CombinedData
				if err = r.open(content.String, &profile); err != nil {
					return err
				}
				a.useProfile(slot, purpose, profile)
			}
		}
	}
	for slot, id := range reuse {
		if a.Refs[slot] != id {
			delete(a.Media, slot)
			a.Refs[slot] = id
			if strings.HasPrefix(slot, "applet_") || strings.HasPrefix(slot, "subject_") || slot == "license" {
				a.clearVerification()
			}
		}
	}
	return nil
}

func (r *Repository) storeProfiles(ctx context.Context, tx *sql.Tx, s Scope, a *application) error {
	for _, slot := range []string{"subject", "subject_principal", "applet_principal", "legal_person", "contact"} {
		if a.Refs[slot] != "" {
			continue
		}
		profile, ok := validatedProfile(a.Form, slot)
		if !ok {
			continue
		}
		cipher, err := r.seal(profile)
		if err != nil {
			return err
		}
		err = r.ids.Insert(ctx, "mp_filing_material", func(id int64) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO mp_filing_material(id,tenant_id,category,purpose,source_id,source_slot,source_revision,content_enc,actor_id,platform)
 VALUES (?,?,?,?,?,?,?,?,?,?)`, id, s.TenantID, profileCategory(slot), slot, a.ID, slot, a.Revision+1, cipher, s.Actor, s.Platform)
			if err == nil {
				a.Refs[slot] = strconv.FormatInt(id, 10)
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}
