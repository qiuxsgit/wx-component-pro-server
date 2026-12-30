package tenant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
)

type KeyActionInfo struct {
	Code         KeyAction `json:"code"`
	Name         string    `json:"name"`
	AccountTypes []int     `json:"account_types"`
}

func KeyActionCatalog() []KeyActionInfo {
	return []KeyActionInfo{
		{KeyCode2Session, "小程序登录换码", []int{2}},
		{KeyGetUnionID, "单用户身份查询", []int{1, 2}},
		{KeySendSubscribeMessage, "小程序订阅消息", []int{2}},
		{KeySendSubscribeNotification, "服务号订阅通知", []int{1}},
		{KeySendTemplateMessage, "服务号模板消息", []int{1}},
		{KeyMessageTarget, "作为消息跳转目标", []int{2}},
		{KeyGetAccessToken, "获取微信令牌", []int{1, 2}},
	}
}

type KeyImpact struct {
	PreviewVersion       string          `json:"preview_version"`
	ConfirmationRequired bool            `json:"confirmation_required"`
	Keys                 []KeyImpactItem `json:"keys"`
	Policy               *KeyPolicy      `json:"policy,omitempty"`
}

type KeyImpactItem struct {
	ID       int64              `json:"id,string"`
	Name     string             `json:"name"`
	Version  int                `json:"version"`
	Accounts []KeyAccountImpact `json:"accounts"`
}

type KeyAccountImpact struct {
	AppID       string                 `json:"appid"`
	Allowed     []KeyAction            `json:"allowed"`
	DeniedBy    map[KeyAction][]string `json:"denied_by"`
	Unavailable []KeyAction            `json:"unavailable"`
	Added       []KeyAction            `json:"added"`
	Removed     []KeyAction            `json:"removed"`
	Restored    []KeyAction            `json:"restored"`
}

func (w *keyWorkspace) available(k PolicyKey, a keyAccount, action KeyAction) bool {
	if !a.Authorized || k.RevokedAt != nil || k.ExpiresAt != nil && !k.ExpiresAt.After(w.now) {
		return false
	}
	if action == KeyGetAccessToken {
		return true
	}
	if a.BoundAt == nil {
		return false
	}
	switch action {
	case KeyGetUnionID:
		return a.Type == 1 && slices.Contains(a.FuncIDs, 24) || a.Type == 2 && slices.Contains(a.FuncIDs, 25)
	case KeySendSubscribeMessage:
		return slices.Contains(a.FuncIDs, 18)
	case KeySendSubscribeNotification:
		return a.VerifiedService && slices.Contains(a.FuncIDs, 89)
	case KeySendTemplateMessage:
		return a.VerifiedService && (slices.Contains(a.FuncIDs, 7) || slices.Contains(a.FuncIDs, 100) || slices.Contains(a.FuncIDs, 101))
	default:
		return true
	}
}

func (w *keyWorkspace) rulesByApp(bindings []KeyBinding, override *KeyPolicy) map[string][]KeyRule {
	rules := map[string][]KeyRule{}
	for _, b := range bindings {
		p := w.policies[b.PolicyCode]
		if override != nil && override.Code == b.PolicyCode {
			p = *override
		}
		for _, app := range b.AppIDs {
			if w.visible(app) {
				rules[app] = append(rules[app], KeyRule{Code: p.Code, Document: p.Document})
			}
		}
	}
	return rules
}

func (w *keyWorkspace) accountChanges(before, after PolicyKey, override *KeyPolicy) []KeyAccountImpact {
	old := w.rulesByApp(before.Bindings, nil)
	next := w.rulesByApp(after.Bindings, override)
	for app := range old {
		if _, ok := next[app]; !ok {
			next[app] = nil
		}
	}
	items := []KeyAccountImpact{}
	for _, app := range slices.Sorted(maps.Keys(next)) {
		if override != nil && !slices.ContainsFunc(next[app], func(rule KeyRule) bool { return rule.Code == override.Code }) {
			continue
		}
		a := w.accounts[app]
		item := KeyAccountImpact{
			AppID: app, Allowed: []KeyAction{}, DeniedBy: map[KeyAction][]string{}, Unavailable: []KeyAction{},
			Added: []KeyAction{}, Removed: []KeyAction{}, Restored: []KeyAction{},
		}
		for _, action := range KeyActions() {
			if !KeyActionApplies(action, a.Type) || action == KeyGetUnionID && a.Type != 1 && a.Type != 2 {
				continue
			}
			was := DecideKeyAction(old[app], action)
			now := DecideKeyAction(next[app], action)
			if len(now.DeniedBy) > 0 {
				item.DeniedBy[action] = now.DeniedBy
			}
			if !now.Allowed {
				if was.Allowed {
					item.Removed = append(item.Removed, action)
				}
				continue
			}
			available := w.available(after, a, action)
			if available {
				item.Allowed = append(item.Allowed, action)
			} else {
				item.Unavailable = append(item.Unavailable, action)
			}
			// 重新授权后原绑定仍生效。即使当前不可用也要确认权限恢复，续期重新可用同样计入新增。
			if !was.Allowed || available && !w.available(before, a, action) {
				item.Added = append(item.Added, action)
				if len(was.DeniedBy) > 0 {
					item.Restored = append(item.Restored, action)
				}
			}
		}
		items = append(items, item)
	}
	return items
}

// 预览只绑定当前操作涉及的账号、策略和密钥。相同权限结论也要核验归属和策略版本。
type keyPreview struct {
	Impact   KeyImpact
	Accounts map[string]keyAccount
	Policies map[string]int
}

func (p *keyPreview) add(w *keyWorkspace, before, after PolicyKey) {
	accounts := w.accountChanges(before, after, p.Impact.Policy)
	p.Impact.Keys = append(p.Impact.Keys, KeyImpactItem{ID: after.ID, Name: after.Name, Version: before.Version, Accounts: accounts})
	for _, a := range accounts {
		p.Accounts[a.AppID] = w.accounts[a.AppID]
		if len(a.Restored) > 0 || slices.Contains(a.Added, KeyGetAccessToken) {
			p.Impact.ConfirmationRequired = true
		}
	}
	for _, bindings := range [][]KeyBinding{before.Bindings, after.Bindings} {
		for _, b := range bindings {
			if slices.ContainsFunc(b.AppIDs, func(app string) bool { _, ok := p.Accounts[app]; return ok }) {
				p.Policies[b.PolicyCode] = w.policies[b.PolicyCode].Version
			}
		}
	}
}

func (p *keyPreview) version(c KeyBindingChange) error {
	raw, err := json.Marshal([]any{c, p})
	if err != nil {
		return err
	}
	hash := sha256.Sum256(raw)
	p.Impact.PreviewVersion = hex.EncodeToString(hash[:])
	return nil
}

// AuditDetail 只记录已校验的绑定和操作差异，不保存策略正文或密钥材料。
func (change KeyBindingChange) AuditDetail(impact KeyImpact) map[string]any {
	detail := map[string]any{"mode": change.Mode}
	if change.Code != "" {
		detail["policy_code"] = change.Code
	}
	if len(change.Bindings) > 0 {
		detail["bindings"] = change.Bindings
	}
	if len(change.Add) > 0 {
		detail["add"] = change.Add
	}
	if len(change.Remove) > 0 {
		detail["remove"] = change.Remove
	}
	keys := []map[string]any{}
	for _, k := range impact.Keys {
		accounts := []map[string]any{}
		for _, a := range k.Accounts {
			accounts = append(accounts, map[string]any{"appid": a.AppID, "added": a.Added, "removed": a.Removed, "restored": a.Restored})
		}
		keys = append(keys, map[string]any{"key_id": strconv.FormatInt(k.ID, 10), "accounts": accounts})
	}
	detail["keys"] = keys
	return detail
}
