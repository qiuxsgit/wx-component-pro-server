package projectmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/project"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
)

func keyActor(i project.Identity) tenant.KeyActor {
	return tenant.KeyActor{TenantID: i.TenantID, UserID: i.UserID, TokenID: i.ID, TokenVersion: i.Version}
}

func (d Services) keyOperation(ctx context.Context, s *project.Store, i project.Identity, a access, name string, raw json.RawMessage) (any, error) {
	repo := tenant.NewRepository(s.DB, s.IDs)
	actor := keyActor(i)
	switch name {
	case "list_key_policies", "list_access_keys", "get_key_permissions":
		catalog, err := repo.KeyCatalog(ctx, actor)
		if err != nil {
			return nil, err
		}
		switch name {
		case "list_key_policies":
			return map[string]any{"items": catalog.Policies, "actions": tenant.KeyActionCatalog()}, nil
		case "list_access_keys":
			return map[string]any{"items": catalog.Keys}, nil
		}
		var id string
		if keyFields(raw, map[string]any{"key_id": &id}) != nil {
			return nil, project.ErrInput
		}
		keyID, ok := parseKeyID(id)
		if !ok {
			return nil, project.ErrInput
		}
		for _, k := range catalog.Keys {
			if k.ID == keyID {
				return k, nil
			}
		}
		return nil, tenant.ErrForbidden
	}

	change, err := keyChange(i, a, name, raw)
	if err != nil {
		return nil, err
	}
	if change.Mode == "create_policy" {
		return applyKeyChange(ctx, repo, change)
	}
	change.Preview = true
	impact, err := repo.ChangeKeyBindings(ctx, change)
	if err != nil || name == "preview_key_change" {
		return impact, err
	}
	if impact.ConfirmationRequired {
		scope := map[string]string{}
		for _, key := range impact.Keys {
			for _, account := range key.Accounts {
				t, ok := a.account(account.AppID)
				if !ok {
					return nil, tenant.ErrForbidden
				}
				scope[t.AppID] = t.Binding
			}
		}
		return d.saveRequest(ctx, i, PendingAction{Tool: name, Arguments: raw, KeyVersion: impact.PreviewVersion, KeyScope: scope})
	}
	change.Preview = false
	change.PreviewVersion = impact.PreviewVersion
	return applyKeyChange(ctx, repo, change)
}

func parseKeyID(id string) (int64, bool) {
	keyID, err := strconv.ParseInt(id, 10, 64)
	return keyID, err == nil && keyID > 0 && id == strconv.FormatInt(keyID, 10)
}

// 只解码本次操作的字段，拒绝重复项，避免确认页与实际执行对同一参数的解释不同。
func keyFields(raw json.RawMessage, fields map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return project.ErrInput
	}
	for dec.More() {
		tok, err := dec.Token()
		k, ok := tok.(string)
		if err != nil || !ok || fields[k] == nil || dec.Decode(fields[k]) != nil {
			return project.ErrInput
		}
		delete(fields, k)
	}
	return nil
}

func keyChange(i project.Identity, a access, name string, raw json.RawMessage) (tenant.KeyBindingChange, error) {
	change := tenant.KeyBindingChange{Actor: keyActor(i)}
	if !a.visible(name) {
		return change, tenant.ErrForbidden
	}
	if name == "preview_key_change" {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return change, project.ErrInput
		}
		name = "update_key_policy"
		if fields["key_id"] != nil {
			name = "patch_key_bindings"
		}
	}
	if _, err := parseExtra(name, raw); err != nil {
		return change, err
	}
	switch name {
	case "create_key_policy", "update_key_policy":
		change.Mode = "create_policy"
		if name == "update_key_policy" {
			change.Mode = "policy"
		}
		err := keyFields(raw, map[string]any{"code": &change.Code, "version": &change.Version, "name": &change.Name, "remark": &change.Remark, "document": &change.Document})
		if err != nil || change.Mode == "policy" && change.Version < 1 {
			return change, project.ErrInput
		}
	case "patch_key_bindings":
		change.Mode = "delta"
		var id string
		if keyFields(raw, map[string]any{"key_id": &id, "version": &change.Version, "add": &change.Add, "remove": &change.Remove}) != nil || change.Version < 1 {
			return change, project.ErrInput
		}
		keyID, ok := parseKeyID(id)
		if !ok {
			return change, project.ErrInput
		}
		change.KeyID = keyID
		for _, group := range [][]tenant.KeyBinding{change.Add, change.Remove} {
			for _, binding := range group {
				for _, app := range binding.AppIDs {
					if _, ok := a.account(app); !ok || !i.AllowsAppID(app) {
						return change, tenant.ErrForbidden
					}
				}
			}
		}
	default:
		return change, project.ErrInput
	}
	return change, nil
}

// 回执仅返回操作对象和新版本，权限明细须重新按当前可见范围查询。
type KeyChangeResult struct {
	State       string         `json:"state"`
	Code        string         `json:"code,omitempty"`
	KeyID       string         `json:"key_id,omitempty"`
	Version     int            `json:"version"`
	AuditDetail map[string]any `json:"-"`
}

func applyKeyChange(ctx context.Context, repo *tenant.Repository, c tenant.KeyBindingChange) (any, error) {
	impact, err := repo.ChangeKeyBindings(ctx, c)
	if err != nil {
		return nil, err
	}
	result := KeyChangeResult{State: "completed", AuditDetail: c.AuditDetail(impact)}
	if p := impact.Policy; p != nil {
		result.Code, result.Version = p.Code, p.Version
	} else {
		result.KeyID, result.Version = strconv.FormatInt(c.KeyID, 10), c.Version+1
	}
	return result, nil
}

func (p *PendingAction) keyApproval(ctx context.Context, s *project.Store, i project.Identity, a access, execute bool) (any, error) {
	if p.KeyVersion == "" || !a.hasKeyScope(p.KeyScope) {
		return nil, tenant.ErrForbidden
	}
	c, err := keyChange(i, a, p.Tool, p.Arguments)
	if err != nil {
		return nil, err
	}
	repo := tenant.NewRepository(s.DB, s.IDs)
	if execute {
		c.PreviewVersion = p.KeyVersion
		return applyKeyChange(ctx, repo, c)
	}
	c.Preview = true
	impact, err := repo.ChangeKeyBindings(ctx, c)
	if err != nil {
		return nil, err
	}
	if !impact.ConfirmationRequired || impact.PreviewVersion != p.KeyVersion {
		return nil, tenant.ErrKeyPolicyConflict
	}
	p.keyImpact = &impact
	return nil, nil
}

func (a access) hasKeyScope(scope map[string]string) bool {
	for app, binding := range scope {
		acct, ok := a.account(app)
		if !ok || !a.token.AllowsAppID(app) || acct.Binding != binding {
			return false
		}
	}
	return len(scope) > 0
}
