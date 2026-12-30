package tenant

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

type KeyAction string

const (
	KeyCode2Session              KeyAction = "mp:Code2Session"
	KeyGetUnionID                KeyAction = "user:GetUnionID"
	KeySendSubscribeMessage      KeyAction = "mp:SendSubscribeMessage"
	KeySendSubscribeNotification KeyAction = "oa:SendSubscribeNotification"
	KeySendTemplateMessage       KeyAction = "oa:SendTemplateMessage"
	KeyMessageTarget             KeyAction = "mp:MessageTarget"
	KeyGetAccessToken            KeyAction = "wechat:GetAccessToken"
)

func KeyActions() []KeyAction {
	return []KeyAction{
		KeyCode2Session, KeyGetUnionID, KeySendSubscribeMessage, KeySendSubscribeNotification,
		KeySendTemplateMessage, KeyMessageTarget, KeyGetAccessToken,
	}
}

type KeyStatement struct {
	Effect string
	Action []KeyAction
}

type KeyDocument struct {
	Version   string
	Statement []KeyStatement
}

type KeyRule struct {
	Code     string
	Document KeyDocument
}

type KeyBinding struct {
	PolicyCode string   `json:"policy_code"`
	AppIDs     []string `json:"appids"`
}

type KeyDecision struct {
	Allowed  bool     `json:"allowed"`
	DeniedBy []string `json:"denied_by"`
}

var ErrKeyDocument = errors.New("密钥策略正文无效")

// 逐个消费必填字段，避免结构体解码忽略大小写或覆盖重复键。
func decodeKeyObject(raw []byte, fields map[string]any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return ErrKeyDocument
	}
	for range len(fields) {
		key, err := d.Token()
		if err != nil {
			return ErrKeyDocument
		}
		name, ok := key.(string)
		if !ok || fields[name] == nil || d.Decode(fields[name]) != nil {
			return ErrKeyDocument
		}
		delete(fields, name)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || d.Decode(new(any)) != io.EOF {
		return ErrKeyDocument
	}
	return nil
}

func ParseKeyDocument(raw []byte) (KeyDocument, error) {
	var doc KeyDocument
	var statements []json.RawMessage
	err := decodeKeyObject(raw, map[string]any{"Version": &doc.Version, "Statement": &statements})
	if err != nil || doc.Version != "1" || len(statements) == 0 {
		return KeyDocument{}, ErrKeyDocument
	}
	for _, data := range statements {
		var stmt KeyStatement
		err := decodeKeyObject(data, map[string]any{"Effect": &stmt.Effect, "Action": &stmt.Action})
		if err != nil || (stmt.Effect != "Allow" && stmt.Effect != "Deny") || len(stmt.Action) == 0 {
			return KeyDocument{}, ErrKeyDocument
		}
		for i, action := range stmt.Action {
			if !slices.Contains(KeyActions(), action) || slices.Contains(stmt.Action[:i], action) {
				return KeyDocument{}, ErrKeyDocument
			}
		}
		doc.Statement = append(doc.Statement, stmt)
	}
	return doc, nil
}

// DecideKeyAction 只接收同一密钥、同一 AppID 的策略，显式拒绝优先。
func DecideKeyAction(rules []KeyRule, action KeyAction) KeyDecision {
	var d KeyDecision
	for _, rule := range rules {
		for _, stmt := range rule.Document.Statement {
			if !slices.Contains(stmt.Action, action) {
				continue
			}
			switch stmt.Effect {
			case "Allow":
				d.Allowed = true
			case "Deny":
				d.DeniedBy = append(d.DeniedBy, rule.Code)
			}
		}
	}
	if len(d.DeniedBy) > 0 {
		d.Allowed = false
		slices.Sort(d.DeniedBy)
		d.DeniedBy = slices.Compact(d.DeniedBy)
	}
	return d
}

// UnmarshalJSON 保持工作台与个人 MCP 的绑定字段和重复键规则一致。
func (b *KeyBinding) UnmarshalJSON(raw []byte) error {
	if err := decodeKeyObject(raw, map[string]any{"policy_code": &b.PolicyCode, "appids": &b.AppIDs}); err != nil {
		return ErrKeyBinding
	}
	return nil
}
