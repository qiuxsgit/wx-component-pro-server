package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcpgrant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type KeyActor struct {
	TenantID, UserID, TokenID int64
	TokenVersion              int
}

type KeyPolicy struct {
	ID       int64       `json:"-"`
	Code     string      `json:"code"`
	Name     string      `json:"name"`
	Remark   string      `json:"remark"`
	Kind     string      `json:"kind"`
	Version  int         `json:"version"`
	Document KeyDocument `json:"document"`
}

type PolicyKey struct {
	ID        int64              `json:"id,string"`
	Name      string             `json:"name"`
	AccessKey string             `json:"access_key,omitempty"`
	Version   int                `json:"version"`
	ExpiresAt *time.Time         `json:"expires_at"`
	RevokedAt *time.Time         `json:"revoked_at"`
	CreatedAt time.Time          `json:"created_at"`
	Bindings  []KeyBinding       `json:"bindings"`
	Accounts  []KeyAccountImpact `json:"accounts"`
}

type KeyCatalog struct {
	Policies []KeyPolicy
	Keys     []PolicyKey
}

type keyAccount struct {
	Type                        int8
	Authorized, VerifiedService bool
	BoundAt                     *time.Time
	FuncIDs                     []int
}

type keyWorkspace struct {
	policies map[string]KeyPolicy
	keys     []PolicyKey
	accounts map[string]keyAccount
	scope    map[string]bool // nil 仅表示工作台；个人令牌即使为空也不能默认全量。
	now      time.Time
}

func (w *keyWorkspace) visible(app string) bool {
	return w.scope == nil || w.scope[app]
}

// 工作台和 MCP 共同从当前成员关系复核管理权。锁住令牌后再读授权，确保确认期间不能换范围。
func keyScope(ctx context.Context, tx *sql.Tx, a KeyActor, grant string) (map[string]bool, error) {
	var memberID int64
	err := tx.QueryRowContext(ctx, `SELECT m.id FROM tenant_member m JOIN account a ON a.id=m.account_id AND a.status=1
		WHERE m.tenant_id=? AND m.account_id=? AND (m.role=? OR (m.role=? AND EXISTS(
		SELECT 1 FROM tenant_role_permission p WHERE p.tenant_id=m.tenant_id AND p.role=m.role AND p.permission_key=?))) FOR SHARE`,
		a.TenantID, a.UserID, tenantperm.RoleOwner, tenantperm.RoleAdmin, tenantperm.AccessKeyManage).Scan(&memberID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrForbidden
	}
	if err != nil {
		return nil, err
	}
	if a.TokenID == 0 && a.TokenVersion == 0 {
		if grant == "key.bind" {
			return nil, ErrForbidden
		}
		return nil, nil
	}
	if grant == "" || a.TokenID <= 0 || a.TokenVersion <= 0 {
		return nil, ErrForbidden
	}
	var version int
	err = tx.QueryRowContext(ctx, `SELECT version FROM project_mcp_token WHERE id=? AND member_id=? AND revoked_at IS NULL FOR SHARE`, a.TokenID, memberID).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) || err == nil && version != a.TokenVersion {
		return nil, ErrForbidden
	}
	if err != nil {
		return nil, err
	}
	features, err := mcpgrant.Features(ctx, tx, mcpgrant.Personal, []int64{a.TokenID})
	if err != nil {
		return nil, err
	}
	if !slices.Contains(features[a.TokenID], "key.read") || !slices.Contains(features[a.TokenID], grant) {
		return nil, ErrForbidden
	}
	resources, err := mcpgrant.Resources(ctx, tx, []int64{a.TokenID})
	if err != nil {
		return nil, err
	}
	scope := map[string]bool{}
	for _, r := range resources[a.TokenID] {
		if r.Type == "authorizer" {
			scope[r.Key] = true
		}
	}
	return scope, nil
}

func (r *Repository) withKeyWorkspace(ctx context.Context, a KeyActor, grant string, fn func(*sql.Tx, *keyWorkspace) error) error {
	return r.withLockedTenant(ctx, a.TenantID, func(tx *sql.Tx, tn *Tenant) error {
		if tn.Status != StatusActive {
			return ErrDisabled
		}
		enabled, err := lockKeyPolicyMode(ctx, tx)
		if err != nil {
			return err
		}
		if !enabled {
			return ErrKeyConflict
		}
		scope, err := keyScope(ctx, tx, a, grant)
		if err != nil {
			return err
		}
		w := &keyWorkspace{scope: scope, accounts: map[string]keyAccount{}, policies: map[string]KeyPolicy{}}
		// 迁出也先锁授权方再清理绑定。读取绑定前锁定当前归属，避免读到迁出前的范围。
		if err := w.loadAccounts(ctx, tx, a.TenantID); err != nil {
			return err
		}
		if scope != nil {
			w.scope = map[string]bool{}
			for app := range w.accounts {
				if scope["*"] || scope[app] {
					w.scope[app] = true
				}
			}
			if len(w.scope) == 0 {
				return ErrForbidden
			}
		}
		if err := w.loadPolicies(ctx, tx, a.TenantID); err != nil {
			return err
		}
		if err := w.loadKeys(ctx, tx, a.TenantID); err != nil {
			return err
		}
		w.now = time.Now()
		return fn(tx, w)
	})
}

func (w *keyWorkspace) loadAccounts(ctx context.Context, tx *sql.Tx, tid int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT appid,account_type,tenant_bound_at,
		COALESCE(auth_status=1 AND (unauthorized_at IS NULL OR tenant_bound_at>=unauthorized_at),0),
		COALESCE(service_type=2 AND JSON_EXTRACT(raw_info,'$.verify_type_info.id')=CAST('0' AS JSON),0),func_ids
		FROM authorizer WHERE tenant_id=? FOR SHARE`, tid)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var app string
		var account keyAccount
		var funcs []byte
		if err := rows.Scan(&app, &account.Type, &account.BoundAt, &account.Authorized, &account.VerifiedService, &funcs); err != nil {
			return err
		}
		if len(funcs) > 0 {
			if err := json.Unmarshal(funcs, &account.FuncIDs); err != nil {
				return err
			}
		}
		w.accounts[app] = account
	}
	return rows.Err()
}

func (w *keyWorkspace) loadPolicies(ctx context.Context, tx *sql.Tx, tid int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,code,name,remark,kind,version,document FROM access_key_policy
		WHERE (tenant_id=-1 AND kind='system') OR (tenant_id=? AND kind IN ('custom','legacy'))`, tid)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var p KeyPolicy
		var raw []byte
		if err := rows.Scan(&p.ID, &p.Code, &p.Name, &p.Remark, &p.Kind, &p.Version, &raw); err != nil {
			return err
		}
		p.Document, err = ParseKeyDocument(raw)
		if err != nil {
			return err
		}
		w.policies[p.Code] = p
	}
	return rows.Err()
}

func (w *keyWorkspace) loadKeys(ctx context.Context, tx *sql.Tx, tid int64) error {
	// 下方按完整代码分组，字节序保证排序规则等价的不同代码不会交错。
	rows, err := tx.QueryContext(ctx, `SELECT k.id,k.name,IF(?,k.access_key,''),k.version,k.expires_at,k.revoked_at,k.created_at,p.code,b.authorizer_appid
		FROM tenant_access_key k LEFT JOIN access_key_policy_binding b ON b.key_id=k.id
		LEFT JOIN access_key_policy p ON p.id=b.policy_id AND ((p.tenant_id=-1 AND p.kind='system') OR (p.tenant_id=k.tenant_id AND p.kind IN ('custom','legacy')))
		WHERE k.tenant_id=? ORDER BY k.created_at DESC,k.access_key,BINARY p.code,b.authorizer_appid FOR SHARE`, w.scope == nil, tid)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var k PolicyKey
		var code, app sql.NullString
		if err := rows.Scan(&k.ID, &k.Name, &k.AccessKey, &k.Version, &k.ExpiresAt, &k.RevokedAt, &k.CreatedAt, &code, &app); err != nil {
			return err
		}
		if len(w.keys) == 0 || w.keys[len(w.keys)-1].ID != k.ID {
			k.Bindings = []KeyBinding{}
			w.keys = append(w.keys, k)
		}
		if app.Valid {
			if !code.Valid {
				return ErrKeyConflict
			}
			last := &w.keys[len(w.keys)-1]
			if len(last.Bindings) == 0 || last.Bindings[len(last.Bindings)-1].PolicyCode != code.String {
				last.Bindings = append(last.Bindings, KeyBinding{PolicyCode: code.String})
			}
			b := &last.Bindings[len(last.Bindings)-1]
			b.AppIDs = append(b.AppIDs, app.String)
		}
	}
	return rows.Err()
}

func (w *keyWorkspace) filter(bindings []KeyBinding) []KeyBinding {
	if w.scope == nil {
		return bindings
	}
	result := []KeyBinding{}
	for _, b := range bindings {
		apps := []string{}
		for _, app := range b.AppIDs {
			if w.visible(app) {
				apps = append(apps, app)
			}
		}
		if len(apps) > 0 {
			result = append(result, KeyBinding{PolicyCode: b.PolicyCode, AppIDs: apps})
		}
	}
	return result
}

func (r *Repository) KeyCatalog(ctx context.Context, actor KeyActor) (KeyCatalog, error) {
	catalog := KeyCatalog{Policies: []KeyPolicy{}, Keys: []PolicyKey{}}
	err := r.withKeyWorkspace(ctx, actor, "key.read", func(_ *sql.Tx, w *keyWorkspace) error {
		for _, p := range w.policies {
			catalog.Policies = append(catalog.Policies, p)
		}
		slices.SortFunc(catalog.Policies, func(a, b KeyPolicy) int { return strings.Compare(a.Code, b.Code) })
		for _, k := range w.keys {
			k.Bindings = w.filter(k.Bindings)
			if w.scope != nil && len(k.Bindings) == 0 {
				continue
			}
			k.Accounts = w.accountChanges(k, k, nil)
			catalog.Keys = append(catalog.Keys, k)
		}
		return nil
	})
	return catalog, err
}
