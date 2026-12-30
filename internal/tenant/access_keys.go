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

// 取令牌不依赖登录会话。工作空间、账号和密钥均须有效，AppID 大小写精确匹配。
func (r *Repository) CheckAccessKey(ctx context.Context, key, app string) (int64, string, error) {
	id, _, enc, err := r.checkKey(ctx, key, app, "")
	return id, enc, err
}

func (r *Repository) CheckUnionIDKey(ctx context.Context, key, app string) (int64, int64, string, error) {
	return r.checkKey(ctx, key, app, ` AND k.allow_unionid=1 AND CAST(s.authorizer_appid AS BINARY)=CAST(a.appid AS BINARY)`)
}

func (r *Repository) CheckCode2SessionKey(ctx context.Context, key, app string) (int64, int64, string, error) {
	return r.checkKey(ctx, key, app, ` AND k.allow_code2session=1 AND a.account_type=2 AND a.tenant_bound_at IS NOT NULL AND CAST(s.authorizer_appid AS BINARY)=CAST(a.appid AS BINARY)`)
}

func (r *Repository) checkKey(ctx context.Context, key, app, condition string) (int64, int64, string, error) {
	var id, tid int64
	var secretEnc string
	var expires *time.Time
	query := `SELECT k.id,k.tenant_id,k.secret_enc,k.expires_at FROM tenant_access_key k
        JOIN tenant t ON t.id=k.tenant_id AND t.status=?
        JOIN access_key_authorizer s ON s.key_id=k.id
        JOIN authorizer a ON a.appid=s.authorizer_appid AND a.tenant_id=k.tenant_id AND a.auth_status=1
        WHERE k.access_key=? AND k.revoked_at IS NULL AND s.authorizer_appid=? AND CAST(a.appid AS BINARY)=?
          AND (a.unauthorized_at IS NULL OR a.tenant_bound_at >= a.unauthorized_at)`
	query += condition
	err := r.db.QueryRowContext(ctx, query, StatusActive, key, app, app).Scan(&id, &tid, &secretEnc, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, "", ErrForbidden
	}
	if err != nil {
		return 0, 0, "", err
	}
	if expires != nil && !expires.After(time.Now()) {
		return 0, 0, "", ErrForbidden
	}
	return id, tid, secretEnc, nil
}

// 仅拼接固定的用途条件，签名入口与跨服务复核共用同一组通道开关。
func messageKeyCondition(kind string) string {
	const current = ` AND a.tenant_bound_at IS NOT NULL AND CAST(s.authorizer_appid AS BINARY)=CAST(a.appid AS BINARY)`
	const service = ` AND a.account_type=1 AND a.service_type=2 AND JSON_EXTRACT(a.raw_info,'$.verify_type_info.id')=CAST('0' AS JSON)`
	switch kind {
	case "mp_subscribe":
		return current + ` AND k.allow_subscribe_send=1 AND a.account_type=2`
	case "oa_subscribe":
		return current + ` AND k.allow_oa_subscribe_send=1` + service
	case "oa_template":
		return current + ` AND k.allow_oa_template_send=1` + service
	}
	return ""
}

func (r *Repository) CheckMessageKey(ctx context.Context, key, app, kind string) (int64, int64, string, error) {
	filter := messageKeyCondition(kind)
	if filter == "" {
		return 0, 0, "", ErrForbidden
	}
	return r.checkKey(ctx, key, app, filter)
}

func (r *Repository) CheckMessageKeyID(ctx context.Context, tid, keyID int64, app, kind string) error {
	filter := messageKeyCondition(kind)
	if filter == "" {
		return ErrForbidden
	}
	var ok bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_access_key k
 JOIN tenant t ON t.id=k.tenant_id AND t.status=1
 JOIN access_key_authorizer s ON s.key_id=k.id
 JOIN authorizer a ON a.appid=s.authorizer_appid AND a.tenant_id=k.tenant_id AND a.auth_status=1
 WHERE k.id=? AND k.tenant_id=? AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at>NOW(6))
 AND a.appid=? AND CAST(a.appid AS BINARY)=?
 AND (a.unauthorized_at IS NULL OR a.tenant_bound_at>=a.unauthorized_at)`+filter+`)`, keyID, tid, app, app).Scan(&ok)
	if err == nil && !ok {
		return ErrForbidden
	}
	return err
}
