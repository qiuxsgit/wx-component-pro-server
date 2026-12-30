package tenant

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

var (
	ErrKeyConflict = errors.New("密钥已变更或已吊销，请刷新列表")
	ErrKeyAccount  = errors.New("请选择当前工作空间内已授权的微信账号")
)

type AccessKeyConfig struct {
	AllowSubscribeSend   bool       `json:"allow_subscribe_send"`
	AllowOASubscribeSend bool       `json:"allow_oa_subscribe_send"`
	AllowOATemplateSend  bool       `json:"allow_oa_template_send"`
	AllowCode2Session    bool       `json:"allow_code2session"`
	AllowUnionID         bool       `json:"allow_unionid"`
	Name                 string     `json:"name"`
	AppIDs               []string   `json:"appids"`
	ExpiresAt            *time.Time `json:"expires_at"`
	Version              int        `json:"version"`
}

type AccessKey struct {
	AccessKeyConfig
	ID        int64      `json:"id,string"`
	Key       string     `json:"access_key"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

func (r *Repository) ListAccessKeys(ctx context.Context, tid int64) ([]AccessKey, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT k.id,k.name,k.access_key,k.expires_at,k.revoked_at,k.created_at,k.version,k.allow_unionid,k.allow_code2session,
        k.allow_subscribe_send,k.allow_oa_subscribe_send,k.allow_oa_template_send,s.authorizer_appid
        FROM tenant_access_key k LEFT JOIN access_key_authorizer s ON s.key_id=k.id
        WHERE k.tenant_id=? ORDER BY k.id DESC,s.authorizer_appid`, tid)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	keys := []AccessKey{}
	for rows.Next() {
		var k AccessKey
		var app sql.NullString
		if err := rows.Scan(&k.ID, &k.Name, &k.Key, &k.ExpiresAt, &k.RevokedAt, &k.CreatedAt, &k.Version, &k.AllowUnionID, &k.AllowCode2Session,
			&k.AllowSubscribeSend, &k.AllowOASubscribeSend, &k.AllowOATemplateSend, &app); err != nil {
			return nil, err
		}
		if len(keys) == 0 || keys[len(keys)-1].ID != k.ID {
			k.AppIDs = []string{}
			keys = append(keys, k)
		}
		if app.Valid {
			last := &keys[len(keys)-1]
			last.AppIDs = append(last.AppIDs, app.String)
		}
	}
	return keys, rows.Err()
}

// 新建时写入密文，编辑只能修改名称、有效期、用途和账号范围。
func (r *Repository) SaveAccessKey(ctx context.Context, tid int64, k *AccessKey, secretEnc string) error {
	create := k.ID == 0
	var err error
	if create {
		k.ID, err = r.ids.Next(ctx, "tenant_access_key")
		if err != nil {
			return err
		}
	}
	ids, err := r.nextIDs(ctx, "access_key_authorizer", len(k.AppIDs))
	if err != nil {
		return err
	}
	return r.withLockedTenant(ctx, tid, func(tx *sql.Tx, tn *Tenant) error {
		if tn.Status != StatusActive {
			return ErrDisabled
		}
		enabled, err := lockKeyPolicyMode(ctx, tx)
		if err != nil {
			return err
		}
		if enabled {
			return ErrKeyConflict
		}
		// 与归属迁移共用授权方行锁，避免迁出后重新写入旧空间的授权。
		for _, app := range k.AppIDs {
			var owned string
			err := tx.QueryRowContext(ctx, `SELECT appid FROM authorizer WHERE appid=? AND tenant_id=? AND auth_status=1
                AND (unauthorized_at IS NULL OR tenant_bound_at >= unauthorized_at) FOR UPDATE`, app, tid).Scan(&owned)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && owned != app) {
				return ErrKeyAccount
			}
			if err != nil {
				return err
			}
		}
		now := time.Now()
		if create {
			_, err := tx.ExecContext(ctx, `INSERT INTO tenant_access_key(id,tenant_id,name,access_key,secret_enc,expires_at,allow_unionid,allow_code2session,
                allow_subscribe_send,allow_oa_subscribe_send,allow_oa_template_send,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				k.ID, tid, k.Name, k.Key, secretEnc, k.ExpiresAt, k.AllowUnionID, k.AllowCode2Session,
				k.AllowSubscribeSend, k.AllowOASubscribeSend, k.AllowOATemplateSend, now, now)
			if err != nil {
				return err
			}
		} else {
			res, err := tx.ExecContext(ctx, `UPDATE tenant_access_key SET name=?,expires_at=?,allow_unionid=?,allow_code2session=?,
                allow_subscribe_send=?,allow_oa_subscribe_send=?,allow_oa_template_send=?,version=version+1,updated_at=?
                WHERE id=? AND tenant_id=? AND version=? AND revoked_at IS NULL`,
				k.Name, k.ExpiresAt, k.AllowUnionID, k.AllowCode2Session,
				k.AllowSubscribeSend, k.AllowOASubscribeSend, k.AllowOATemplateSend, now, k.ID, tid, k.Version)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				return ErrKeyConflict
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM access_key_authorizer WHERE key_id=?", k.ID); err != nil {
				return err
			}
		}
		for i, app := range k.AppIDs {
			if _, err := tx.ExecContext(ctx, "INSERT INTO access_key_authorizer(id,key_id,authorizer_appid) VALUES(?,?,?)", ids[i], k.ID, app); err != nil {
				return err
			}
		}
		return nil
	})
}

func (r *Repository) RevokeAccessKey(ctx context.Context, tid, id int64) error {
	now := time.Now()
	res, err := r.db.ExecContext(ctx, `UPDATE tenant_access_key SET revoked_at=?,updated_at=?,version=version+1
        WHERE tenant_id=? AND id=? AND revoked_at IS NULL`, now, now, tid, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrKeyConflict
	}
	return err
}

func (r *Repository) CheckAccessKey(ctx context.Context, key, app string) (int64, string, error) {
	id, _, enc, err := r.checkKey(ctx, app, KeyGetAccessToken, "k.access_key=?", key)
	return id, enc, err
}

func (r *Repository) CheckUnionIDKey(ctx context.Context, key, app string) (int64, int64, string, error) {
	return r.checkKey(ctx, app, KeyGetUnionID, "k.access_key=?", key)
}

func (r *Repository) CheckCode2SessionKey(ctx context.Context, key, app string) (int64, int64, string, error) {
	return r.checkKey(ctx, app, KeyCode2Session, "k.access_key=?", key)
}

func messageKeyAction(kind string) KeyAction {
	switch kind {
	case "mp_subscribe":
		return KeySendSubscribeMessage
	case "oa_subscribe":
		return KeySendSubscribeNotification
	case "oa_template":
		return KeySendTemplateMessage
	}
	return ""
}

func (r *Repository) CheckMessageKey(ctx context.Context, key, app, kind string) (int64, int64, string, error) {
	return r.checkKey(ctx, app, messageKeyAction(kind), "k.access_key=?", key)
}

func (r *Repository) CheckMessageKeyID(ctx context.Context, tid, keyID int64, app, kind string) error {
	return r.CheckKeyAction(ctx, tid, keyID, app, messageKeyAction(kind))
}

func (r *Repository) CheckKeyAction(ctx context.Context, tid, keyID int64, appID string, action KeyAction) error {
	_, _, _, err := r.checkKey(ctx, appID, action, "k.tenant_id=? AND k.id=?", tid, keyID)
	return err
}

// 模式和范围由同一条 SQL 读取，切换后即使新绑定为空也不会使用旧范围。
const keyScopeJoins = `
	JOIN access_key_policy_state m ON m.id=-1
	LEFT JOIN access_key_authorizer s ON m.enabled=0 AND s.key_id=k.id
		AND s.authorizer_appid=a.appid AND BINARY s.authorizer_appid=BINARY a.appid
	LEFT JOIN access_key_policy_binding b ON m.enabled=1 AND b.key_id=k.id
		AND b.authorizer_appid=BINARY a.appid
	LEFT JOIN access_key_policy p ON p.id=b.policy_id AND
		((p.tenant_id=-1 AND p.kind='system') OR (p.tenant_id=k.tenant_id AND p.kind IN ('legacy','custom')))`

// 只拼接内部固定的密钥定位条件，签名入口和按 ID 复核共用全部账号与动作检查。
func (r *Repository) checkKey(ctx context.Context, app string, action KeyAction, selector string, args ...any) (int64, int64, string, error) {
	const bound = ` AND a.tenant_bound_at IS NOT NULL`
	filter := ""
	switch action {
	case KeyGetAccessToken, KeyGetUnionID:
	case KeyCode2Session, KeySendSubscribeMessage, KeyMessageTarget:
		filter = bound
	case KeySendSubscribeNotification, KeySendTemplateMessage:
		filter = bound + ` AND a.service_type=2 AND JSON_EXTRACT(a.raw_info,'$.verify_type_info.id')=CAST('0' AS JSON)`
	default:
		return 0, 0, "", ErrForbidden
	}
	query := `SELECT k.id,k.tenant_id,k.secret_enc,a.account_type,m.enabled,
		k.allow_unionid,k.allow_code2session,k.allow_subscribe_send,k.allow_oa_subscribe_send,k.allow_oa_template_send,
		p.code,p.document
		FROM tenant_access_key k JOIN tenant t ON t.id=k.tenant_id AND t.status=1
		JOIN authorizer a ON a.tenant_id=k.tenant_id AND a.auth_status=1` + keyScopeJoins + `
		WHERE ` + selector + ` AND a.appid=? AND CAST(a.appid AS BINARY)=?
		AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>?)
		AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at)
		AND (s.id IS NOT NULL OR b.id IS NOT NULL)` + filter
	// expires_at 以应用本地时间写入 DATETIME，不能依赖数据库会话的时区。
	rows, err := r.db.QueryContext(ctx, query, append(args, app, app, time.Now())...)
	if err != nil {
		return 0, 0, "", err
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	var id, tid int64
	var enc string
	var rules []KeyRule
	for rows.Next() {
		var typ int8
		var enabled bool
		var c AccessKeyConfig
		var code sql.NullString
		var raw []byte
		if err := rows.Scan(&id, &tid, &enc, &typ, &enabled, &c.AllowUnionID, &c.AllowCode2Session,
			&c.AllowSubscribeSend, &c.AllowOASubscribeSend, &c.AllowOATemplateSend, &code, &raw); err != nil {
			return 0, 0, "", err
		}
		if !enabled {
			if LegacyKeyRules(c, typ)[action] {
				return id, tid, enc, nil
			}
			return 0, 0, "", ErrForbidden
		}
		if !KeyActionApplies(action, typ) || !code.Valid {
			return 0, 0, "", ErrForbidden
		}
		doc, err := ParseKeyDocument(raw)
		if err != nil {
			return 0, 0, "", err
		}
		rules = append(rules, KeyRule{Code: code.String, Document: doc})
	}
	if err := rows.Err(); err != nil {
		return 0, 0, "", err
	}
	if !DecideKeyAction(rules, action).Allowed {
		return 0, 0, "", ErrForbidden
	}
	return id, tid, enc, nil
}
