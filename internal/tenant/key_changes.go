package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

var (
	ErrKeyBinding        = errors.New("请检查名称、有效期、策略代码和账号绑定")
	ErrKeyPolicyConflict = errors.New("策略代码重复或授权已变更，请重新核对")
)

type KeyBindingChange struct {
	Actor                 KeyActor
	Mode                  string
	KeyID                 int64
	Version               int
	Name, Code, Remark    string
	Document              json.RawMessage
	ExpiresAt             *time.Time
	Bindings, Add, Remove []KeyBinding
	Preview               bool   `json:"-"`
	PreviewVersion        string `json:"-"`
	AccessKey, SecretEnc  string `json:"-"`
}

func (r *Repository) ChangeKeyBindings(ctx context.Context, c KeyBindingChange) (KeyImpact, error) {
	grant := ""
	switch c.Mode {
	case "create_policy", "policy":
		grant = "key.policy"
	case "delta":
		grant = "key.bind"
	case "create", "replace", "append":
	default:
		return KeyImpact{}, ErrKeyBinding
	}
	// 个人令牌可用 key.read 单独预览。提交始终要求对应写权限。
	if c.Preview && c.Actor.TokenID > 0 && (c.Mode == "delta" || c.Mode == "policy") {
		grant = "key.read"
	}
	c.Name = strings.TrimSpace(c.Name)
	if c.ExpiresAt != nil {
		local := c.ExpiresAt.Local().Truncate(time.Microsecond)
		c.ExpiresAt = &local
	}
	p := keyPreview{Impact: KeyImpact{Keys: []KeyImpactItem{}}, Accounts: map[string]keyAccount{}, Policies: map[string]int{}}
	err := r.withKeyWorkspace(ctx, c.Actor, grant, func(tx *sql.Tx, w *keyWorkspace) error {
		var before, after PolicyKey
		if c.Mode == "create_policy" || c.Mode == "policy" {
			if err := p.planPolicy(w, c); err != nil {
				return err
			}
		} else {
			var err error
			before, after, err = w.planKey(c)
			if err != nil {
				return err
			}
			p.add(w, before, after)
		}
		if err := p.version(c); err != nil {
			return err
		}
		if c.Preview {
			return nil
		}
		if c.Mode != "create_policy" && c.PreviewVersion != p.Impact.PreviewVersion {
			return ErrKeyPolicyConflict
		}
		if p.Impact.Policy != nil {
			return r.writePolicy(ctx, tx, c.Actor.TenantID, p.Impact.Policy)
		}
		if err := r.writeKey(ctx, tx, w, c, before, &after); err != nil {
			return err
		}
		p.Impact.Keys[0].ID = after.ID
		return nil
	})
	if err != nil {
		return KeyImpact{}, err
	}
	return p.Impact, nil
}

func validKeyName(name string) bool { return name != "" && utf8.RuneCountInString(name) <= 64 }

func (p *keyPreview) planPolicy(w *keyWorkspace, c KeyBindingChange) error {
	if !validKeyName(c.Name) || utf8.RuneCountInString(c.Remark) > 255 || c.KeyID != 0 || c.ExpiresAt != nil || c.Bindings != nil || c.Add != nil || c.Remove != nil {
		return ErrKeyBinding
	}
	next := KeyPolicy{Code: c.Code, Kind: "custom", Name: c.Name, Remark: c.Remark, Version: 1}
	if c.Mode == "create_policy" {
		if c.Version != 0 || !validKeyName(c.Code) || c.Code == "." || c.Code == ".." ||
			strings.ContainsAny(c.Code, "/?#\\") || strings.IndexFunc(c.Code, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return ErrKeyBinding
		}
		for code := range w.policies {
			if strings.EqualFold(code, c.Code) {
				return ErrKeyPolicyConflict
			}
		}
	} else {
		prev, ok := w.policies[c.Code]
		if !ok {
			return ErrNotFound
		}
		if prev.Kind != "custom" {
			return ErrForbidden
		}
		if prev.Version != c.Version {
			return ErrKeyPolicyConflict
		}
		next.ID = prev.ID
		next.Version = prev.Version + 1
	}
	doc, err := ParseKeyDocument(c.Document)
	if err != nil {
		return err
	}
	next.Document = doc
	p.Impact.Policy = &next
	for _, k := range w.keys {
		for _, b := range k.Bindings {
			if b.PolicyCode != c.Code {
				continue
			}
			for _, app := range b.AppIDs {
				if !w.visible(app) {
					return ErrForbidden
				}
				if _, owned := w.accounts[app]; !owned {
					return ErrKeyAccount
				}
			}
			p.Impact.ConfirmationRequired = true
			p.add(w, k, k)
		}
	}
	return nil
}

func (r *Repository) writePolicy(ctx context.Context, tx *sql.Tx, tid int64, p *KeyPolicy) error {
	raw, err := json.Marshal(p.Document)
	if err != nil {
		return err
	}
	if p.ID != 0 {
		_, err = tx.ExecContext(ctx, `UPDATE access_key_policy SET name=?,remark=?,document=?,version=? WHERE tenant_id=? AND id=? AND kind='custom'`, p.Name, p.Remark, string(raw), p.Version, tid, p.ID)
		return err
	}
	err = r.ids.Insert(ctx, "access_key_policy", func(id int64) error {
		p.ID = id
		_, err := tx.ExecContext(ctx, `INSERT INTO access_key_policy(id,tenant_id,code,name,remark,document,kind) VALUES(?,?,?,?,?,?,'custom')`, id, tid, p.Code, p.Name, p.Remark, string(raw))
		return err
	})
	if database.IsDuplicateKey(err, "uk_key_policy_code") {
		return ErrKeyPolicyConflict
	}
	return err
}

func (w *keyWorkspace) planKey(c KeyBindingChange) (PolicyKey, PolicyKey, error) {
	var before, after PolicyKey
	if c.Mode != "create" {
		for _, k := range w.keys {
			if k.ID == c.KeyID {
				before = k
				break
			}
		}
		if before.ID == 0 || w.scope != nil && len(w.filter(before.Bindings)) == 0 {
			return before, after, ErrNotFound
		}
		if before.Version != c.Version || before.RevokedAt != nil {
			return before, after, ErrKeyConflict
		}
	} else if c.KeyID != 0 || c.Version != 0 {
		return before, after, ErrKeyBinding
	}
	after = before
	if c.Mode == "create" || c.Mode == "replace" {
		// 单独管理绑定时允许原样保留已过期的时间，不自动续期。
		unchanged := before.ExpiresAt != nil && c.ExpiresAt != nil && c.ExpiresAt.Equal(*before.ExpiresAt) && c.Name == before.Name
		if !validKeyName(c.Name) || c.ExpiresAt != nil && !unchanged && !c.ExpiresAt.After(w.now) {
			return before, after, ErrKeyBinding
		}
		after.Name, after.ExpiresAt = c.Name, c.ExpiresAt
	} else if c.Name != "" || c.ExpiresAt != nil {
		return before, after, ErrKeyBinding
	}
	var err error
	after.Bindings, err = w.mergeBindings(before.Bindings, c)
	return before, after, err
}

type bindingSet map[string]map[string]bool

func bindingPairs(bindings []KeyBinding) bindingSet {
	set := bindingSet{}
	for _, b := range bindings {
		set[b.PolicyCode] = map[string]bool{}
		for _, app := range b.AppIDs {
			set[b.PolicyCode][app] = true
		}
	}
	return set
}

func (w *keyWorkspace) mergeBindings(current []KeyBinding, c KeyBindingChange) ([]KeyBinding, error) {
	old := bindingPairs(current)
	next := bindingPairs(current)
	if c.Mode == "delta" {
		if c.Bindings != nil || len(c.Add)+len(c.Remove) == 0 {
			return nil, ErrKeyBinding
		}
	} else {
		if c.Add != nil || c.Remove != nil || len(c.Bindings) == 0 {
			return nil, ErrKeyBinding
		}
		c.Add = c.Bindings
		if c.Mode != "append" {
			next = bindingSet{}
		}
	}
	for i, bindings := range [][]KeyBinding{c.Remove, c.Add} {
		removing := i == 0
		seen := map[string]bool{}
		for _, b := range bindings {
			code := b.PolicyCode
			p, ok := w.policies[code]
			if !ok || seen[code] || len(b.AppIDs) == 0 {
				return nil, ErrKeyBinding
			}
			seen[code] = true
			if c.Mode == "append" && old[code] != nil {
				return nil, ErrKeyConflict
			}
			if next[code] == nil {
				next[code] = map[string]bool{}
			}
			for _, app := range b.AppIDs {
				if !w.visible(app) {
					return nil, ErrForbidden
				}
				a, owned := w.accounts[app]
				if !owned {
					return nil, ErrKeyAccount
				}
				if removing {
					if !next[code][app] {
						return nil, ErrKeyConflict
					}
					delete(next[code], app)
					continue
				}
				if next[code][app] || c.Mode == "delta" && old[code][app] {
					return nil, ErrKeyConflict
				}
				if !old[code][app] {
					if p.Kind == "legacy" {
						return nil, ErrForbidden
					}
					if !a.Authorized {
						return nil, ErrKeyAccount
					}
				}
				next[code][app] = true
			}
		}
	}
	var result []KeyBinding
	for _, code := range slices.Sorted(maps.Keys(next)) {
		if len(next[code]) > 0 {
			result = append(result, KeyBinding{PolicyCode: code, AppIDs: slices.Sorted(maps.Keys(next[code]))})
		}
	}
	if len(result) == 0 {
		return nil, ErrKeyBinding
	}
	return result, nil
}

// 只写实际增删的账号对。局部更新既不删除也不重新插入不可见的绑定。
func (r *Repository) writeKey(ctx context.Context, tx *sql.Tx, w *keyWorkspace, c KeyBindingChange, before PolicyKey, k *PolicyKey) error {
	if k.ID == 0 {
		if c.AccessKey == "" || c.SecretEnc == "" {
			return ErrKeyBinding
		}
		err := r.ids.Insert(ctx, "tenant_access_key", func(id int64) error {
			k.ID = id
			_, err := tx.ExecContext(ctx, `INSERT INTO tenant_access_key(id,tenant_id,name,access_key,secret_enc,expires_at,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
				id, c.Actor.TenantID, k.Name, c.AccessKey, c.SecretEnc, k.ExpiresAt, w.now, w.now)
			return err
		})
		if err != nil {
			return err
		}
	} else if c.Mode == "replace" {
		if _, err := tx.ExecContext(ctx, `UPDATE tenant_access_key SET name=?,expires_at=?,version=version+1,updated_at=? WHERE id=? AND tenant_id=?`,
			k.Name, k.ExpiresAt, w.now, k.ID, c.Actor.TenantID); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE tenant_access_key SET version=version+1,updated_at=? WHERE id=? AND tenant_id=?`,
		w.now, k.ID, c.Actor.TenantID); err != nil {
		return err
	}
	old, next := bindingPairs(before.Bindings), bindingPairs(k.Bindings)
	for code, apps := range old {
		for app := range apps {
			if next[code][app] {
				continue
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM access_key_policy_binding WHERE key_id=? AND policy_id=? AND authorizer_appid=?", k.ID, w.policies[code].ID, app); err != nil {
				return err
			}
		}
	}
	for code, apps := range next {
		for app := range apps {
			if old[code][app] {
				continue
			}
			err := r.ids.Insert(ctx, "access_key_policy_binding", func(id int64) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO access_key_policy_binding(id,key_id,policy_id,authorizer_appid) VALUES(?,?,?,?)`, id, k.ID, w.policies[code].ID, app)
				return err
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}
