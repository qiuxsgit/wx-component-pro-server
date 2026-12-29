package authorizer

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
)

const ukAuthorizerToken = "uk_authorizer_token_appid"

// [重要] 写入一律走两个窄方法：SaveRefreshToken（只碰 refresh_token 相关列）与
// SaveAccessToken（只碰 access_token 相关列），不提供全字段覆盖的 Upsert。
// 「授权回调首次同时拿到 refresh_token 与 access_token」这类场景按顺序调用两次
// 即可——每个授权方一生只走一两次，多一次往返毫无代价。全覆盖 API 是陷阱：
// 调用方漏带任何字段都会把该字段静默清空，refresh_token 一旦被清空只能让商户
// 重新授权（微信不提供查询接口）。

// Repository 只做 SQL，不含业务判断。
type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// NewRepository 构造仓储。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

// GetToken 按授权方 appid 取令牌记录；不存在返回 ErrNotFound。
func (r *Repository) GetToken(ctx context.Context, appID string) (*Token, error) {
	const q = `SELECT id, authorizer_appid, access_token, expires_at,
		refresh_token, refresh_token_updated_at, created_at, updated_at
		FROM authorizer_token WHERE authorizer_appid = ?`

	var t Token
	err := r.db.QueryRowContext(ctx, q, appID).Scan(
		&t.ID, &t.AuthorizerAppID, &t.AccessToken, &t.ExpiresAt,
		&t.RefreshToken, &t.RefreshTokenUpdatedAt, &t.CreatedAt, &t.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("authorizer.Repository.GetToken(%s): %w", appID, err)
	}
	return &t, nil
}

// SaveAccessToken 只更新 access_token 与其过期时刻，**在 SQL 层面就不可能触及 refresh_token**。
//
// 令牌刷新是高频路径（每个授权方约每 2 小时一次），走全覆盖的写法会带来两个风险：
// 调用方漏带 RefreshToken 就静默清空它；以及「读回—写回」之间被并发写者更新时把旧值推回去
// （lost update）。refresh_token 不可再生——微信不提供查询接口，丢了只能让商户重新授权。
// 因此这条路径用窄 UPDATE，从结构上消除这两种可能。
//
// expiresAt 是值类型而非指针：这个方法只服务于"刚取号成功"这一条路径，调用方
// 永远有一个具体的过期时刻可传。若是指针，调用方一旦手误传 nil 就会把该列写成
// NULL，而 Load() 把 expires_at 为 NULL 的记录判为 token.ErrNoStored——
// 一次成功取号反而被静默作废，且不会有任何报错。
//
// 记录不存在时返回 ErrNotFound：没有 refresh_token 就不该有 access_token，
// 静默建行会掩盖调用顺序错误。
func (r *Repository) SaveAccessToken(ctx context.Context, appID, accessToken string, expiresAt time.Time) error {
	existing, err := r.GetToken(ctx, appID)
	if err != nil {
		return err
	}

	now := time.Now()
	const q = `UPDATE authorizer_token SET access_token = ?, expires_at = ?, updated_at = ? WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, accessToken, expiresAt, now, existing.ID); err != nil {
		return fmt.Errorf("authorizer.Repository.SaveAccessToken(%s): %w", appID, err)
	}
	return nil
}

// ClearAccessToken 只清空 access_token 与其过期时刻，供管理端人工作废令牌使用。
//
// 与 SaveAccessToken 同属窄方法：**在 SQL 层面就碰不到 refresh_token**。
// 这一点在这里比别处更要紧 —— 作废令牌是运维在"这个 token 用不了了"的焦躁下点的，
// 若它顺手把不可再生的 refresh_token 也清了，代价是让商户重新授权一遍。
//
// 行不存在时返回 nil：目标状态（本地没有可用的 access_token）已经满足。
// 不看 RowsAffected 的理由同 SaveAccessToken —— 驱动返回的是「已变更」而非
// 「已匹配」行数，重复清空同一行会返回 0，据此判"不存在"会误报。
func (r *Repository) ClearAccessToken(ctx context.Context, appID string) error {
	const q = `UPDATE authorizer_token SET access_token = '', expires_at = NULL, updated_at = ?
		WHERE authorizer_appid = ?`

	if _, err := r.db.ExecContext(ctx, q, time.Now(), appID); err != nil {
		return fmt.Errorf("authorizer.Repository.ClearAccessToken(%s): %w", appID, err)
	}
	return nil
}

// SaveRefreshToken 只更新 refresh_token，不动 access_token。
// 授权回调与令牌刷新都走这里——refresh_token 是长期凭据，误清就要商户重新授权。
//
// 不走「先查全部字段、拼一个只填了 RefreshToken 的空壳 Token、再整条 UPDATE」这种写法：
// 两次查询之间若有并发写者插入了带真实 access_token 的行，第二次查询会命中「已存在」，
// 于是把那个空壳整条 UPDATE 进去，把刚插入的 access_token/expires_at 覆盖成空——
// 且无任何报错。这里自己完成插入与并发冲突处理，全程只碰 refresh_token 相关列，
// 避免这个窗口。
func (r *Repository) SaveRefreshToken(ctx context.Context, appID, refreshToken string) error {
	now := time.Now()

	existing, err := r.GetToken(ctx, appID)
	switch {
	case err == nil:
		return r.updateRefreshTokenOnly(ctx, existing.ID, refreshToken, now)
	case !errors.Is(err, ErrNotFound):
		return fmt.Errorf("authorizer.Repository.SaveRefreshToken 查重: %w", err)
	}

	const insertQ = `INSERT INTO authorizer_token
		(id, authorizer_appid, access_token, expires_at, refresh_token,
		 refresh_token_updated_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`

	insertErr := r.ids.Insert(ctx, "authorizer_token", func(id int64) error {
		_, err := r.db.ExecContext(ctx, insertQ,
			id, appID, "", nil, refreshToken, &now, now, now)
		return err
	})
	if insertErr == nil {
		return nil
	}

	if !database.IsDuplicateKey(insertErr, ukAuthorizerToken) {
		return fmt.Errorf("authorizer.Repository.SaveRefreshToken(%s): %w", appID, insertErr)
	}
	existing, err = r.GetToken(ctx, appID)
	if err != nil {
		return fmt.Errorf("authorizer.Repository.SaveRefreshToken 冲突后回查: %w", err)
	}
	return r.updateRefreshTokenOnly(ctx, existing.ID, refreshToken, now)
}

func (r *Repository) updateRefreshTokenOnly(ctx context.Context, id int64, refreshToken string, now time.Time) error {
	const q = `UPDATE authorizer_token
		SET refresh_token = ?, refresh_token_updated_at = ?, updated_at = ? WHERE id = ?`
	if _, err := r.db.ExecContext(ctx, q, refreshToken, now, now, id); err != nil {
		return fmt.Errorf("authorizer.Repository.updateRefreshTokenOnly(%d): %w", id, err)
	}
	return nil
}

const ukAuthorizerProfile = "uk_authorizer_appid"

// [重要] 本包的写入一律用窄方法，每个方法只 SET 它职责范围内的列。
//
// 不提供"传一个结构体进来我全写"的全覆盖方法：Go 的值类型分不清「调用方故意要清空该字段」
// 与「调用方忘了读回该字段」，两种意图糊在同一条 UPDATE 里，漏带字段就静默清空且无报错。
// authorizer_token 曾用过那种形态并两次发作，最终被删除——这里从第一天就不给它机会。

func (r *Repository) MPNameAuditID(ctx context.Context, appID string) (int64, error) {
	var audit int64
	err := r.db.QueryRowContext(ctx, "SELECT mp_name_audit_id FROM authorizer WHERE appid=?", appID).Scan(&audit)
	return audit, err
}

func (r *Repository) SaveMPNameAudit(ctx context.Context, appID string, audit int64) error {
	_, err := r.db.ExecContext(ctx, "UPDATE authorizer SET mp_name_audit_id=?,updated_at=? WHERE appid=?", audit, time.Now(), appID)
	return err
}

// SyncIdentity 只同步微信已生效的名称与头像。未下发的字段保留原值。
func (r *Repository) SyncIdentity(ctx context.Context, appID, nick, head string, accountType int8) error {
	const q = `UPDATE authorizer SET nick_name=COALESCE(NULLIF(?, ''),nick_name),
		head_img=COALESCE(NULLIF(?, ''),head_img),updated_at=? WHERE appid=? AND auth_status=? AND account_type=?`
	_, err := r.db.ExecContext(ctx, q, nick, head, time.Now(), appID, AuthStatusAuthorized, accountType)
	return err
}

// GetProfile 按 appid 取账号信息；不存在返回 ErrNotFound。
func (r *Repository) GetProfile(ctx context.Context, appID string) (*Profile, error) {
	const q = `SELECT id, appid, account_type, nick_name, head_img, user_name, alias,
		principal_name, service_type, verify_type, func_ids, raw_info,
		auth_status, authorized_at, unauthorized_at, created_at, updated_at
		FROM authorizer WHERE appid = ?`

	p, err := scanProfileRow(r.db.QueryRowContext(ctx, q, appID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("authorizer.Repository.GetProfile(%s): %w", appID, err)
	}
	return p, nil
}

// rowScanner 只取 *sql.Row 与 *sql.Rows 都有的 Scan 方法，
// 让 scanProfileRow 同时服务单条查询（GetProfile）与多行遍历（ListProfiles）。
type rowScanner interface {
	Scan(dest ...any) error
}

// scanProfileRow 把一行结果扫进 Profile，含 func_ids / raw_info 两个 JSON 列的处理。
//
// GetProfile 与 ListProfiles 共用本函数：JSON 列的处理只应有一份，
// 两份拷贝日后必然漂移。
func scanProfileRow(s rowScanner) (*Profile, error) {
	var p Profile
	var funcIDs, rawInfo []byte
	if err := s.Scan(
		&p.ID, &p.AppID, &p.AccountType, &p.NickName, &p.HeadImg, &p.UserName, &p.Alias,
		&p.PrincipalName, &p.ServiceType, &p.VerifyType, &funcIDs, &rawInfo,
		&p.AuthStatus, &p.AuthorizedAt, &p.UnauthorizedAt, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if len(funcIDs) > 0 {
		if err := json.Unmarshal(funcIDs, &p.FuncIDs); err != nil {
			return nil, fmt.Errorf("解析 func_ids: %w", err)
		}
	}
	p.RawInfo = rawInfo
	return &p, nil
}

// SaveProfile 只写账号信息列（含 func_ids / raw_info），**不碰 auth_status 与两个状态时间列**。
// 授权状态的变更走 SetAuthStatus——两者职责分开，避免一次拉取账号信息就把状态覆盖掉。
func (r *Repository) SaveProfile(ctx context.Context, p *Profile) error {
	now := time.Now()

	funcIDs, err := json.Marshal(p.FuncIDs)
	if err != nil {
		return fmt.Errorf("authorizer.Repository.SaveProfile 序列化 func_ids: %w", err)
	}
	var rawInfo any
	if len(p.RawInfo) > 0 {
		rawInfo = string(p.RawInfo)
	}

	existing, err := r.GetProfile(ctx, p.AppID)
	switch {
	case err == nil:
		return r.updateProfile(ctx, existing.ID, p, string(funcIDs), rawInfo, now)
	case !errors.Is(err, ErrNotFound):
		return fmt.Errorf("authorizer.Repository.SaveProfile 查重: %w", err)
	}

	const insertQ = `INSERT INTO authorizer
		(id, appid, account_type, nick_name, head_img, user_name, alias, principal_name,
		 service_type, verify_type, func_ids, raw_info, auth_status, authorized_at,
		 unauthorized_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	insertErr := r.ids.Insert(ctx, "authorizer", func(id int64) error {
		// 新建行时状态取"已授权"：只有走到这里才说明刚拿到授权信息。
		if _, err := r.db.ExecContext(ctx, insertQ,
			id, p.AppID, p.AccountType, p.NickName, p.HeadImg, p.UserName, p.Alias, p.PrincipalName,
			p.ServiceType, p.VerifyType, string(funcIDs), rawInfo, AuthStatusAuthorized, &now,
			nil, now, now); err != nil {
			return err
		}
		p.ID = id
		p.CreatedAt = now
		p.UpdatedAt = now
		return nil
	})
	if insertErr == nil {
		return nil
	}

	if !database.IsDuplicateKey(insertErr, ukAuthorizerProfile) {
		return fmt.Errorf("authorizer.Repository.SaveProfile(%s): %w", p.AppID, insertErr)
	}
	existing, err = r.GetProfile(ctx, p.AppID)
	if err != nil {
		return fmt.Errorf("authorizer.Repository.SaveProfile 冲突后回查: %w", err)
	}
	return r.updateProfile(ctx, existing.ID, p, string(funcIDs), rawInfo, now)
}

func (r *Repository) updateProfile(ctx context.Context, id int64, p *Profile, funcIDs string, rawInfo any, now time.Time) error {
	const q = `UPDATE authorizer SET account_type = ?, nick_name = ?, head_img = ?, user_name = ?,
		alias = ?, principal_name = ?, service_type = ?, verify_type = ?, func_ids = ?,
		raw_info = ?, updated_at = ? WHERE id = ?`

	if _, err := r.db.ExecContext(ctx, q,
		p.AccountType, p.NickName, p.HeadImg, p.UserName, p.Alias, p.PrincipalName,
		p.ServiceType, p.VerifyType, funcIDs, rawInfo, now, id); err != nil {
		return fmt.Errorf("authorizer.Repository.updateProfile(%d): %w", id, err)
	}
	p.ID = id
	p.UpdatedAt = now
	return nil
}

// authStatusWrite 把「状态 → 该写哪一列」集中在一处：UPDATE 语句与 INSERT 的时间列
// 必须同步变化，拆成两个各自的 switch 迟早会走偏（一边加了状态另一边忘了）。
type authStatusWrite struct {
	updateQ        string
	authorizedAt   *time.Time
	unauthorizedAt *time.Time
}

func newAuthStatusWrite(status int8, at time.Time) (authStatusWrite, bool) {
	switch status {
	case AuthStatusAuthorized:
		return authStatusWrite{
			updateQ:      `UPDATE authorizer SET auth_status = ?, authorized_at = ?, updated_at = ? WHERE id = ?`,
			authorizedAt: &at,
		}, true
	case AuthStatusUnauthorized:
		return authStatusWrite{
			updateQ:        `UPDATE authorizer SET auth_status = ?, unauthorized_at = ?, updated_at = ? WHERE id = ?`,
			unauthorizedAt: &at,
		}, true
	default:
		return authStatusWrite{}, false
	}
}

// SetAuthStatus 只写授权状态与对应的时间列，不碰任何账号信息列。
// 取消授权时写 unauthorized_at，重新授权时写 authorized_at——两个时间各自独立，互不清空。
//
// [重要] 账号信息行不存在时**补建一条只有状态的最小行**，不返回 ErrNotFound。
// 账号信息行可能缺失（授权落库时账号信息那一步失败只记 Warn，不中断）；
// 若这里报错，取消授权事件会被管线标成 failed，而回调对微信恒返 success（微信不重推）、
// 幂等键又会拦掉重推——「该商户已取消」这个事实将永远无处存放，令牌服务还会继续拿失效的
// refresh_token 每 2 小时打一次微信。宁可先落状态，账号信息等 updateauthorized 或对账补拉。
func (r *Repository) SetAuthStatus(ctx context.Context, appID string, status int8, at time.Time) error {
	// 状态校验必须在任何 DB 访问之前：非法状态不该先白跑一次 SELECT，
	// 且提前返回让这条分支不依赖真库即可被单测覆盖。
	w, ok := newAuthStatusWrite(status, at)
	if !ok {
		return fmt.Errorf("authorizer.Repository.SetAuthStatus(%s): 未知授权状态 %d", appID, status)
	}

	existing, err := r.GetProfile(ctx, appID)
	switch {
	case err == nil:
		return r.updateAuthStatus(ctx, existing.ID, appID, w.updateQ, status, at)
	case errors.Is(err, ErrNotFound):
		return r.insertStatusOnlyProfile(ctx, appID, status, at, w)
	default:
		return fmt.Errorf("authorizer.Repository.SetAuthStatus(%s): %w", appID, err)
	}
}

func (r *Repository) updateAuthStatus(ctx context.Context, id int64, appID, q string, status int8, at time.Time) error {
	now := time.Now()
	if _, err := r.db.ExecContext(ctx, q, status, at, now, id); err != nil {
		return fmt.Errorf("authorizer.Repository.SetAuthStatus(%s): %w", appID, err)
	}
	return nil
}

// insertStatusOnlyProfile 补建「只有 appid 与授权状态」的最小账号信息行，
// 其余账号信息列留零值，等后续 updateauthorized 事件或对账补拉填齐。
func (r *Repository) insertStatusOnlyProfile(ctx context.Context, appID string, status int8, at time.Time, w authStatusWrite) error {
	now := time.Now()

	const insertQ = `INSERT INTO authorizer
		(id, appid, account_type, nick_name, head_img, user_name, alias, principal_name,
		 service_type, verify_type, func_ids, raw_info, auth_status, authorized_at,
		 unauthorized_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	insertErr := r.ids.Insert(ctx, "authorizer", func(id int64) error {
		_, err := r.db.ExecContext(ctx, insertQ,
			id, appID, 0, "", "", "", "", "", 0, 0, nil, nil, status,
			w.authorizedAt, w.unauthorizedAt, now, now)
		return err
	})
	if insertErr == nil {
		return nil
	}

	// 并发下两个实例可能同时判定"不存在"，后到者撞唯一键：回查转 UPDATE，不向上报错。
	if !database.IsDuplicateKey(insertErr, ukAuthorizerProfile) {
		return fmt.Errorf("authorizer.Repository.SetAuthStatus 补建账号信息行(%s): %w", appID, insertErr)
	}
	existing, err := r.GetProfile(ctx, appID)
	if err != nil {
		return fmt.Errorf("authorizer.Repository.SetAuthStatus 冲突后回查(%s): %w", appID, err)
	}
	return r.updateAuthStatus(ctx, existing.ID, appID, w.updateQ, status, at)
}

// ListAppIDs 列出全部已落库**账号信息**的授权方 appid。
//
// [重要] 这**不是**「本地有没有这个授权方」的判据——判据是凭据在不在，见
// ListAppIDsWithRefreshToken。两张表本来就可能不同步：账号信息可再生（拉一次微信即可），
// 凭据不可再生。拿本表当判据，遇到「有凭据但缺账号信息」就会误报成「需要商户重新授权」,
// 而那是本项目最不该发的指令。
//
// 本方法的唯一用途是找出「有凭据但缺账号信息」的账号——那类只需后续补拉，不影响凭据。
//
// 不加 ORDER BY：本项目主键由 Redis 取号，不保证单调，用 id 表达顺序是错的
// （见 .claude/rules/coding/database.md）；调用方需要顺序时自己排序。
func (r *Repository) ListAppIDs(ctx context.Context) ([]string, error) {
	const q = `SELECT appid FROM authorizer`
	return r.listAppIDs(ctx, q, "authorizer.Repository.ListAppIDs")
}

// ListAppIDsWithRefreshToken 列出**持有非空 refresh_token** 的授权方 appid。
//
// 这是「本地还认不认这个授权方」的权威判据：refresh_token 不可再生——微信只在
// api_query_auth 与授权推送事件里下发，不提供查询接口。有它就还能继续换令牌，
// 没有它才是真的「需要商户重新授权」（设计文档 §8）。
func (r *Repository) ListAppIDsWithRefreshToken(ctx context.Context) ([]string, error) {
	const q = `SELECT authorizer_appid FROM authorizer_token WHERE refresh_token <> ''`
	return r.listAppIDs(ctx, q, "authorizer.Repository.ListAppIDsWithRefreshToken")
}

func (r *Repository) listAppIDs(ctx context.Context, q, op string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer rows.Close() //nolint:errcheck // 只读游标

	var out []string
	for rows.Next() {
		var appID string
		if err := rows.Scan(&appID); err != nil {
			return nil, fmt.Errorf("%s 扫描: %w", op, err)
		}
		out = append(out, appID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s 遍历: %w", op, err)
	}
	return out, nil
}

// ListProfiles 列出全部授权方账号信息，供管理端左栏渲染。
//
// 不分页：本服务商只服务自己的账号，量级是个位数到十几个。
// 排序用 created_at 而非 id（主键由 Redis INCR 生成，不保证单调）。
func (r *Repository) ListProfiles(ctx context.Context) ([]*Profile, error) {
	const q = `SELECT id, appid, account_type, nick_name, head_img, user_name, alias,
		principal_name, service_type, verify_type, func_ids, raw_info,
		auth_status, authorized_at, unauthorized_at, created_at, updated_at
		FROM authorizer ORDER BY created_at ASC`

	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("authorizer.Repository.ListProfiles: %w", err)
	}
	defer rows.Close() //nolint:errcheck // 只读游标

	var out []*Profile
	for rows.Next() {
		p, err := scanProfileRow(rows)
		if err != nil {
			return nil, fmt.Errorf("authorizer.Repository.ListProfiles 扫描: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("authorizer.Repository.ListProfiles 遍历: %w", err)
	}
	return out, nil
}
