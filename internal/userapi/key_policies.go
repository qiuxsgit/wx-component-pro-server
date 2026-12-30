package userapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"

	"github.com/gin-gonic/gin"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/httpx"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/oplog"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenant"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/tenantperm"
)

type KeyPolicyStore interface {
	KeyPoliciesEnabled(context.Context) (bool, error)
	KeyCatalog(context.Context, tenant.KeyActor) (tenant.KeyCatalog, error)
	ChangeKeyBindings(context.Context, tenant.KeyBindingChange) (tenant.KeyImpact, error)
}

func (a *API) registerKeyPolicies(g *gin.RouterGroup) {
	const policies = "/tenants/:tid/access-key-policies"
	const keys = "/tenants/:tid/access-keys"
	const perm = tenantperm.AccessKeyManage
	a.reg(g, "GET", policies, perm, "", a.keyPolicies)
	a.reg(g, "GET", policies+"/:code", perm, "", a.keyPolicies)
	a.reg(g, "POST", policies, perm, "access_key.policy.create", a.keyChange("create_policy"))
	a.reg(g, "PUT", policies+"/:code", perm, "access_key.policy.update", a.keyChange("policy"))
	a.reg(g, "POST", keys+"/:id/bindings", perm, "access_key.bind", a.keyChange("append"))
	a.reg(g, "POST", keys+"/preview", perm, "access_key.preview", a.keyChange("preview"))
}

func workspaceKeyActor(c *gin.Context) tenant.KeyActor {
	return tenant.KeyActor{TenantID: tenantID(c), UserID: currentUser(c).ID}
}

func (a *API) keyPolicies(c *gin.Context) {
	catalog, err := a.deps.AccessKeys.KeyCatalog(c.Request.Context(), workspaceKeyActor(c))
	if err != nil {
		fail(c, err)
		return
	}
	code := c.Param("code")
	if code == "" {
		httpx.OK(c, gin.H{"actions": tenant.KeyActionCatalog(), "items": catalog.Policies})
		return
	}
	for _, p := range catalog.Policies {
		if p.Code != code {
			continue
		}
		keys := []gin.H{}
		for _, k := range catalog.Keys {
			for _, b := range k.Bindings {
				if b.PolicyCode == code {
					keys = append(keys, gin.H{"id": strconv.FormatInt(k.ID, 10), "name": k.Name, "version": k.Version, "appids": b.AppIDs})
				}
			}
		}
		httpx.OK(c, gin.H{"policy": p, "keys": keys})
		return
	}
	fail(c, tenant.ErrNotFound)
}

// 每个入口只接受本次操作可写的字段。预览与提交共用解码，不允许重复字段或在正文中重定向操作对象。
func readKeyChange(c *gin.Context, mode string) (tenant.KeyBindingChange, []byte, error) {
	change := tenant.KeyBindingChange{Actor: workspaceKeyActor(c), Mode: mode, Preview: mode == "preview"}
	var public []byte
	if c.GetHeader("X-Workspace-Request") != "1" {
		return change, nil, tenant.ErrKeyBinding
	}
	d := json.NewDecoder(c.Request.Body)
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return change, nil, tenant.ErrKeyBinding
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		tok, err := d.Token()
		name, ok := tok.(string)
		var raw json.RawMessage
		if err != nil || !ok || fields[name] != nil || d.Decode(&raw) != nil {
			return change, nil, tenant.ErrKeyBinding
		}
		fields[name] = raw
	}
	if _, err := d.Token(); err != nil || d.Decode(new(any)) != io.EOF {
		return change, nil, tenant.ErrKeyBinding
	}
	allowed := map[string]any{}
	if change.Preview {
		if json.Unmarshal(fields["mode"], &change.Mode) != nil || change.Mode == "create_policy" {
			return change, nil, tenant.ErrKeyBinding
		}
		delete(fields, "mode")
	} else if mode != "create_policy" {
		allowed["preview_version"] = &change.PreviewVersion
	}
	switch change.Mode {
	case "create", "replace", "append":
		allowed["bindings"] = &change.Bindings
		if change.Mode != "append" {
			allowed["name"] = &change.Name
			allowed["expires_at"] = &change.ExpiresAt
		}
		if change.Mode == "create" {
			if !change.Preview {
				allowed["client_public_key"] = &public
			}
		} else {
			allowed["version"] = &change.Version
			id := c.Param("id")
			if change.Preview {
				if json.Unmarshal(fields["key_id"], &id) != nil {
					return change, nil, tenant.ErrKeyBinding
				}
				delete(fields, "key_id")
			}
			var ok bool
			if change.KeyID, ok = positiveID(id); !ok {
				return change, nil, tenant.ErrKeyBinding
			}
		}
	case "create_policy", "policy":
		allowed["name"] = &change.Name
		allowed["remark"] = &change.Remark
		allowed["document"] = &change.Document
		if change.Mode == "create_policy" {
			allowed["code"] = &change.Code
		} else {
			allowed["version"] = &change.Version
			change.Code = c.Param("code")
			if change.Preview {
				allowed["policy_code"] = &change.Code
			}
		}
	default:
		return change, nil, tenant.ErrKeyBinding
	}
	for name, raw := range fields {
		if allowed[name] == nil || json.Unmarshal(raw, allowed[name]) != nil {
			return change, nil, tenant.ErrKeyBinding
		}
	}
	return change, public, nil
}

func (a *API) keyChange(mode string) gin.HandlerFunc {
	return func(c *gin.Context) {
		change, public, err := readKeyChange(c, mode)
		if err != nil {
			httpx.ErrorL(c, 400, "请在工作台内提交完整的策略或密钥配置")
			return
		}
		var serverPublic []byte
		if mode == "create" {
			var ok bool
			change.AccessKey, change.SecretEnc, serverPublic, ok = a.issueWorkspaceKey(c, public)
			if !ok {
				return
			}
		}
		impact, err := a.deps.AccessKeys.ChangeKeyBindings(c.Request.Context(), change)
		switch {
		case errors.Is(err, tenant.ErrKeyPolicyConflict):
			httpx.ErrorL(c, 409, tenant.ErrKeyPolicyConflict.Error())
			return
		case errors.Is(err, tenant.ErrKeyBinding):
			httpx.ErrorL(c, 400, tenant.ErrKeyBinding.Error())
			return
		case errors.Is(err, tenant.ErrKeyDocument):
			httpx.ErrorL(c, 400, tenant.ErrKeyDocument.Error())
			return
		case err != nil:
			fail(c, err)
			return
		}
		if change.Preview {
			httpx.OK(c, impact)
			return
		}
		oplog.SetDetail(c, keyChangeDetail(change, impact))
		switch mode {
		case "create_policy":
			httpx.Created(c, impact.Policy)
		case "policy":
			httpx.OK(c, impact.Policy)
		case "create":
			httpx.Created(c, gin.H{"id": strconv.FormatInt(impact.Keys[0].ID, 10), "access_key": change.AccessKey, "server_public_key": serverPublic})
		default:
			httpx.NoData(c)
		}
	}
}

func keyChangeDetail(change tenant.KeyBindingChange, impact tenant.KeyImpact) map[string]any {
	detail := gin.H{"mode": change.Mode}
	if change.Code != "" {
		detail["policy_code"] = change.Code
	}
	if len(change.Bindings) > 0 {
		detail["bindings"] = change.Bindings
	}
	keys := []gin.H{}
	for _, k := range impact.Keys {
		accounts := []gin.H{}
		for _, a := range k.Accounts {
			accounts = append(accounts, gin.H{"appid": a.AppID, "added": a.Added, "removed": a.Removed, "restored": a.Restored})
		}
		keys = append(keys, gin.H{"key_id": strconv.FormatInt(k.ID, 10), "accounts": accounts})
	}
	detail["keys"] = keys
	return detail
}
