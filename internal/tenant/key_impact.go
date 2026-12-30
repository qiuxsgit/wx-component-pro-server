package tenant

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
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
	if !a.Authorized || !KeyActionApplies(action, a.Type) || k.RevokedAt != nil || k.ExpiresAt != nil && !k.ExpiresAt.After(w.now) {
		return false
	}
	switch action {
	case KeyGetAccessToken, KeyGetUnionID:
		return true
	case KeySendSubscribeNotification, KeySendTemplateMessage:
		return a.BoundAt != nil && a.VerifiedService
	default:
		return a.BoundAt != nil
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
			was := DecideKeyAction(old[app], action)
			now := DecideKeyAction(next[app], action)
			if len(now.DeniedBy) > 0 {
				item.DeniedBy[action] = now.DeniedBy
			}
			available := w.available(after, a, action)
			if !available {
				item.Unavailable = append(item.Unavailable, action)
			} else if now.Allowed {
				item.Allowed = append(item.Allowed, action)
			}
			prev := was.Allowed && w.available(before, a, action)
			current := now.Allowed && available
			if current && !prev {
				item.Added = append(item.Added, action)
				if len(was.DeniedBy) > 0 {
					item.Restored = append(item.Restored, action)
				}
			}
			if prev && !current {
				item.Removed = append(item.Removed, action)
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
