package tenant

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
)

const keyPolicyMode = "SELECT enabled FROM access_key_policy_state WHERE id=-1"

func (r *Repository) KeyPoliciesEnabled(ctx context.Context) (bool, error) {
	var enabled bool
	err := r.db.QueryRowContext(ctx, keyPolicyMode).Scan(&enabled)
	return enabled, err
}

// 新旧写入都先锁空间，再读当前模式。切换后即使没有绑定也不能回读旧开关。
func lockKeyPolicyMode(ctx context.Context, tx *sql.Tx) (bool, error) {
	var enabled bool
	err := tx.QueryRowContext(ctx, keyPolicyMode+" FOR SHARE").Scan(&enabled)
	return enabled, err
}

// KeyActionApplies 只判断账号类型，账号状态、服务号认证和归属版本由入口另行核验。
func KeyActionApplies(action KeyAction, typ int8) bool {
	switch action {
	case KeyCode2Session, KeySendSubscribeMessage, KeyMessageTarget:
		return typ == 2
	case KeySendSubscribeNotification, KeySendTemplateMessage:
		return typ == 1
	case KeyGetAccessToken, KeyGetUnionID:
		return true
	}
	return false
}

// LegacyKeyRules 固化旧操作的账号类型范围。认证、吊销等动态条件仍在调用时检查。
func LegacyKeyRules(c AccessKeyConfig, typ int8) map[KeyAction]bool {
	return map[KeyAction]bool{
		KeyGetAccessToken:            true,
		KeyMessageTarget:             typ == 2,
		KeyGetUnionID:                c.AllowUnionID,
		KeyCode2Session:              typ == 2 && c.AllowCode2Session,
		KeySendSubscribeMessage:      typ == 2 && c.AllowSubscribeSend,
		KeySendSubscribeNotification: typ == 1 && c.AllowOASubscribeSend,
		KeySendTemplateMessage:       typ == 1 && c.AllowOATemplateSend,
	}
}

type legacyKeyScope struct {
	keyID, tid int64
	app        string
	typ        int8
	config     AccessKeyConfig
}

func legacyKeyScopes(ctx context.Context, tx *sql.Tx) ([]legacyKeyScope, error) {
	// 保留失效、吊销和已过期密钥的范围。只有仍然归属该空间的精确 AppID 可进入新绑定。
	rows, err := tx.QueryContext(ctx, `SELECT k.id,k.tenant_id,a.appid,a.account_type,
		k.allow_code2session,k.allow_unionid,k.allow_subscribe_send,k.allow_oa_subscribe_send,k.allow_oa_template_send
		FROM tenant_access_key k JOIN access_key_authorizer s ON s.key_id=k.id
		JOIN authorizer a ON a.appid=s.authorizer_appid AND BINARY a.appid=BINARY s.authorizer_appid
		AND a.tenant_id=k.tenant_id FOR UPDATE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err covers iteration errors.
	var scopes []legacyKeyScope
	for rows.Next() {
		var s legacyKeyScope
		c := &s.config
		if err := rows.Scan(&s.keyID, &s.tid, &s.app, &s.typ, &c.AllowCode2Session, &c.AllowUnionID,
			&c.AllowSubscribeSend, &c.AllowOASubscribeSend, &c.AllowOATemplateSend); err != nil {
			return nil, err
		}
		scopes = append(scopes, s)
	}
	return scopes, rows.Err()
}

// 一份旧开关组合在同一空间内复用，不能因操作目录扩充而自动增加授权。
func legacyKeyDocument(c AccessKeyConfig) (string, KeyDocument) {
	var mask int
	var actions []KeyAction
	for i, item := range []struct {
		enabled bool
		action  KeyAction
	}{
		{c.AllowCode2Session, KeyCode2Session},
		{c.AllowUnionID, KeyGetUnionID},
		{c.AllowSubscribeSend, KeySendSubscribeMessage},
		{c.AllowOASubscribeSend, KeySendSubscribeNotification},
		{c.AllowOATemplateSend, KeySendTemplateMessage},
	} {
		if item.enabled {
			mask |= 1 << i
			actions = append(actions, item.action)
		}
	}
	if mask == 0 {
		return "", KeyDocument{}
	}
	return fmt.Sprintf("Legacy%02d", mask), KeyDocument{Version: "1", Statement: []KeyStatement{{Effect: "Allow", Action: actions}}}
}

func (r *Repository) bindLegacyKeys(ctx context.Context, tx *sql.Tx, scopes []legacyKeyScope) error {
	type policy struct {
		tid  int64
		code string
	}
	created := make(map[policy]int64)
	for _, s := range scopes {
		ids := []int64{-3} // TokenAccess
		if s.typ == 2 {
			ids = append(ids, -4) // MessageTarget
		}
		code, doc := legacyKeyDocument(s.config)
		if code != "" {
			p := policy{s.tid, code}
			if _, ok := created[p]; !ok {
				raw, err := json.Marshal(doc)
				if err != nil {
					return err
				}
				err = r.ids.Insert(ctx, "access_key_policy", func(id int64) error {
					created[p] = id
					_, err := tx.ExecContext(ctx, `INSERT INTO access_key_policy(id,tenant_id,code,name,document,kind)
						VALUES(?,?,?,?,?,'legacy')`, id, s.tid, code, "原密钥授权 "+code, string(raw))
					return err
				})
				if err != nil {
					return err
				}
			}
			ids = append(ids, created[p])
		}
		for _, policyID := range ids {
			err := r.ids.Insert(ctx, "access_key_policy_binding", func(id int64) error {
				_, err := tx.ExecContext(ctx, `INSERT INTO access_key_policy_binding(id,key_id,policy_id,authorizer_appid)
					VALUES(?,?,?,?)`, id, s.keyID, policyID, s.app)
				return err
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// 预置策略可单独复用，空库和未被旧密钥引用的策略也必须逐项核对。
func verifyKeyPresets(ctx context.Context, tx *sql.Tx) error {
	expected := map[int64]struct {
		code    string
		actions []KeyAction
	}{
		-1: {"UserIdentity", []KeyAction{KeyCode2Session, KeyGetUnionID}},
		-2: {"MessageSend", []KeyAction{KeySendSubscribeMessage, KeySendSubscribeNotification, KeySendTemplateMessage}},
		-3: {"TokenAccess", []KeyAction{KeyGetAccessToken}},
		-4: {"MessageTarget", []KeyAction{KeyMessageTarget}},
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,code,document FROM access_key_policy WHERE tenant_id=-1 AND kind='system' FOR UPDATE`)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	for rows.Next() {
		var id int64
		var code string
		var raw []byte
		if err := rows.Scan(&id, &code, &raw); err != nil {
			return err
		}
		doc, err := ParseKeyDocument(raw)
		want, ok := expected[id]
		if err != nil || !ok || code != want.code || len(doc.Statement) != 1 || doc.Statement[0].Effect != "Allow" {
			return fmt.Errorf("密钥策略 %d 与系统预置不符", id)
		}
		slices.Sort(doc.Statement[0].Action)
		slices.Sort(want.actions)
		if !slices.Equal(doc.Statement[0].Action, want.actions) {
			return fmt.Errorf("密钥策略 %d 与系统预置不符", id)
		}
		delete(expected, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(expected) > 0 {
		return errors.New("缺少系统预置密钥策略")
	}
	return nil
}

// 从库中回读每个实际绑定，核对每一对密钥与账号，空范围也不能出现额外绑定。
func verifyKeyBindings(ctx context.Context, tx *sql.Tx, scopes []legacyKeyScope) error {
	type pair struct {
		id  int64
		app string
	}
	actual := make(map[pair][]KeyRule)
	rows, err := tx.QueryContext(ctx, `SELECT b.key_id,b.authorizer_appid,b.policy_id,p.code,p.document
		FROM access_key_policy_binding b LEFT JOIN tenant_access_key k ON k.id=b.key_id
		LEFT JOIN access_key_policy p ON p.id=b.policy_id AND
			((p.tenant_id=-1 AND p.kind='system') OR (p.tenant_id=k.tenant_id AND p.kind='legacy'))`)
	if err != nil {
		return err
	}
	defer rows.Close() //nolint:errcheck // rows.Err covers iteration errors.
	for rows.Next() {
		var key pair
		var policyID int64
		var rule KeyRule
		var raw []byte
		if err := rows.Scan(&key.id, &key.app, &policyID, &rule.Code, &raw); err != nil {
			return err
		}
		rule.Document, err = ParseKeyDocument(raw)
		if err != nil {
			return err
		}
		if policyID < 0 && policyID != -3 && policyID != -4 {
			return errors.New("迁移出现额外系统策略")
		}
		actual[key] = append(actual[key], rule)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range scopes {
		key := pair{s.keyID, s.app}
		for action, want := range LegacyKeyRules(s.config, s.typ) {
			got := DecideKeyAction(actual[key], action)
			if (got.Allowed && KeyActionApplies(action, s.typ)) != want || len(got.DeniedBy) > 0 {
				return fmt.Errorf("密钥 %d 操作 %s 迁移不等价", s.keyID, action)
			}
		}
		delete(actual, key)
	}
	if len(actual) != 0 {
		return errors.New("迁移出现额外密钥绑定")
	}
	return nil
}

// MigrateKeyPolicies 仅由第二阶段发布调用。以与 SaveAccessKey 相同的顺序锁空间和模式，
// 在一次事务中核对最后一笔旧写入并切换。重复发布不会恢复任何已移除的授权。
func MigrateKeyPolicies(ctx context.Context, db *sql.DB, loadIDs func(context.Context) (*idgen.Generator, error)) error {
	enabled, err := NewRepository(db, nil).KeyPoliciesEnabled(ctx)
	if err != nil || enabled {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit
	var n int64
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tenant FOR UPDATE").Scan(&n); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, keyPolicyMode+" FOR UPDATE").Scan(&enabled); err != nil || enabled {
		return err
	}
	if err := verifyKeyPresets(ctx, tx); err != nil {
		return err
	}
	scopes, err := legacyKeyScopes(ctx, tx)
	if err != nil {
		return err
	}
	if len(scopes) > 0 {
		ids, err := loadIDs(ctx)
		if err != nil {
			return err
		}
		if err := NewRepository(db, ids).bindLegacyKeys(ctx, tx, scopes); err != nil {
			return err
		}
	}
	if err := verifyKeyBindings(ctx, tx, scopes); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE access_key_policy_state SET enabled=1 WHERE id=-1"); err != nil {
		return err
	}
	return tx.Commit()
}
