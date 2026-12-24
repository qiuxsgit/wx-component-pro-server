package callback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/database"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/releasecheck"
)

// Repository 只做 SQL。
type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

// NewRepository 构造仓储。
func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

// InsertOrReclaim 落一条流水，或在撞幂等键时判断能不能复用原行重来一次。
//
// [重要] 它取代了原来「撞键即跳过」的 Insert。改动的病根是这样一对组合：
// 「落库过就算处理过」+「/wx 恒返 success」——微信不重推，所以 QueryAuth 一次瞬时失败
// 就等于该商户的 refresh_token 永久拿不到（微信不提供查 refresh_token 的接口）。
// 现在原行是 failed 的话，微信 5 秒后重推的同一条事件会真的重跑一遍。
//
// 三种模式与后续行为见 InsertMode 的注释。
func (r *Repository) InsertOrReclaim(ctx context.Context, e *Event) (InsertMode, error) {
	const q = `INSERT INTO callback_event
		(id, tenant_id, source, authorizer_appid, info_type, msg_type, idempotency_key,
		 raw_encrypted, payload, process_status, process_error, received_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

	var duplicated bool
	err := r.ids.Insert(ctx, "callback_event", func(id int64) error {
		var payload any
		if len(e.Payload) > 0 {
			payload = string(e.Payload)
		}

		_, err := r.db.ExecContext(ctx, q,
			id, e.TenantID, e.Source, e.AuthorizerAppID, e.InfoType, e.MsgType, e.IdempotencyKey,
			e.RawEncrypted, payload, e.ProcessStatus, e.ProcessError, e.ReceivedAt)
		if err != nil {
			// 幂等键撞了不是错误，交给下面回查那一行判断。
			// 判的是索引名而非裸 1062，否则主键冲突会被一起吞掉。
			if database.IsDuplicateKey(err, "uk_callback_idem") {
				duplicated = true
				return nil
			}
			return err
		}
		e.ID = id
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("callback.Repository.InsertOrReclaim: %w", err)
	}
	if !duplicated {
		return ModeFresh, nil
	}

	id, status, err := r.findByIdempotencyKey(ctx, e)
	if err != nil {
		return 0, err
	}
	// 只有 failed 值得重来。
	//
	// **0 received 一律跳过**：「另一实例正在处理中」与「某实例崩了留下的残行」在这里
	// 区分不开，跳过是安全的一侧 —— 微信 20 秒就放弃重推，等不到任何残行超时窗口。
	// 残行的补救是管理端筛 status=0 且 received_at 偏早的记录，走回放。
	if !e.canReclaim(status) {
		return ModeSkip, nil
	}

	// [重要] **这是全仓唯一允许用 RowsAffected 判命中的地方。**
	// 数据库规范禁它的理由是「驱动返回已变更而非已匹配行数，原值写入得 0 会误报不存在」——
	// 而这条 CAS 的 WHERE process_status = 2 配上 SET process_status = 0
	// 保证了**命中必然产生真实变更**，那个前提在此处不成立。
	// 它在这里的作用是并发裁判：多实例同时收到重推时，只有抢到的那个能重跑。
	const casQ = `UPDATE callback_event
		SET process_status = ?, process_error = '', received_at = ?
		WHERE id = ? AND process_status = ?`

	res, err := r.db.ExecContext(ctx, casQ, StatusReceived, e.ReceivedAt, id, StatusFailed)
	if err != nil {
		return 0, fmt.Errorf("callback.Repository.InsertOrReclaim CAS 抢占(%d): %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("callback.Repository.InsertOrReclaim 读 RowsAffected(%d): %w", id, err)
	}
	if n == 0 {
		// 没抢到：别的实例已经把它从 failed 挪走了，那边会处理。
		return ModeSkip, nil
	}
	e.ID = id
	return ModeReclaimed, nil
}

func (e *Event) canReclaim(status int8) bool {
	// 专用号的授权码只能使用一次。即使 Redis 已过期，也保留原来的发送结果。
	_, dedicated := releasecheck.Lookup(e.AuthorizerAppID)
	return status == StatusFailed && !dedicated
}

// findByIdempotencyKey 按幂等键回查行 id 与当前处理状态。
func (r *Repository) findByIdempotencyKey(ctx context.Context, event *Event) (int64, int8, error) {
	const q = `SELECT id, process_status, tenant_id FROM callback_event WHERE idempotency_key = ?`

	var id int64
	var status int8
	err := r.db.QueryRowContext(ctx, q, event.IdempotencyKey).Scan(&id, &status, &event.TenantID)
	if errors.Is(err, sql.ErrNoRows) {
		// 撞了唯一键却查不到那一行：只可能是它在这两步之间被删掉了
		// （本服务没有内置清理命令，留存期由部署方按 received_at 手工分批删除，
		// 正好删在这个间隙）。当成跳过，不是故障。
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("callback.Repository.findByIdempotencyKey: %w", err)
	}
	return id, status, nil
}

// MarkProcessed 更新处理结果。
func (r *Repository) MarkProcessed(ctx context.Context, id int64, status int8, processErr string) error {
	const q = `UPDATE callback_event SET process_status = ?, process_error = ? WHERE id = ?`

	// 不用 RowsAffected 判断"存在与否"：驱动默认返回"已变更"而非"已匹配"行数，
	// 原值写入会得到 0，导致误报不存在。
	if _, err := r.db.ExecContext(ctx, q, status, truncate(processErr, 512), id); err != nil {
		return fmt.Errorf("callback.Repository.MarkProcessed(%d): %w", id, err)
	}
	return nil
}

// truncate 按字符数截断，上限对应 process_error 列的 VARCHAR(512) 字符宽度。
// 必须按 rune 而非 byte 切：错误信息含中文，按字节切会在多字节字符中间断开，
// 产生非法 UTF-8 会被严格模式的 MySQL 拒收。
func truncate(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

// listColumns 刻意不含 payload 与 raw_encrypted。
//
// [重要] payload 按设计存的是**全量解密内容，含 ticket 等凭据**。列表页一次拉几十行，
// 每行都拖着凭据穿过 JSON 序列化、日志、浏览器内存，风险与收益完全不成比例。
// 要看内容走 GetByID 单条取。
const listColumns = `id, source, authorizer_appid, info_type, msg_type, idempotency_key,
	process_status, process_error, received_at`

// buildFilter 把 ListFilter 翻译成 WHERE 子句与参数。
func buildFilter(f ListFilter) (string, []any) {
	where := " WHERE 1=1"
	args := make([]any, 0, 3)
	if f.Scope != nil {
		where += " AND tenant_id = ?"
		args = append(args, f.Scope.TenantID)
		if f.Scope.AccountID != nil {
			where += " AND EXISTS (SELECT 1 FROM member_authorizer m WHERE m.tenant_id=callback_event.tenant_id AND m.account_id=? AND m.authorizer_appid=callback_event.authorizer_appid)"
			args = append(args, *f.Scope.AccountID)
		}
	}
	if f.InfoType != "" {
		where += " AND info_type = ?"
		args = append(args, f.InfoType)
	}
	if f.AuthorizerAppID != "" {
		where += " AND authorizer_appid = ?"
		args = append(args, f.AuthorizerAppID)
	}
	if f.Status != nil {
		where += " AND process_status = ?"
		args = append(args, *f.Status)
	}
	return where, args
}

// List 按条件分页查询流水，不含 payload 与 raw_encrypted。
//
// 排序用 received_at 而非 id：主键由 Redis INCR 生成，不保证连续或单调，
// 补号或跨实例后按 id 排会错序。
func (r *Repository) List(ctx context.Context, f ListFilter) ([]*Event, error) {
	where, args := buildFilter(f)
	q := `SELECT ` + listColumns + ` FROM callback_event` + where +
		` ORDER BY received_at DESC LIMIT ? OFFSET ?`
	args = append(args, f.Limit, f.Offset)

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("callback.Repository.List: %w", err)
	}
	defer rows.Close() //nolint:errcheck // 只读游标

	var out []*Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.Source, &e.AuthorizerAppID, &e.InfoType, &e.MsgType,
			&e.IdempotencyKey, &e.ProcessStatus, &e.ProcessError, &e.ReceivedAt); err != nil {
			return nil, fmt.Errorf("callback.Repository.List 扫描: %w", err)
		}
		out = append(out, &e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("callback.Repository.List 遍历: %w", err)
	}
	return out, nil
}

// CountByFilter 返回符合条件的总条数，供分页显示。
func (r *Repository) CountByFilter(ctx context.Context, f ListFilter) (int, error) {
	where, args := buildFilter(f)

	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM callback_event`+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("callback.Repository.CountByFilter: %w", err)
	}
	return n, nil
}

// GetByID 取单条流水，**含 payload 与 raw_encrypted**——详情页要看内容，重放要用密文。
func (r *Repository) GetByID(ctx context.Context, id int64) (*Event, error) {
	return r.GetFiltered(ctx, id, ListFilter{})
}

func (r *Repository) GetFiltered(ctx context.Context, id int64, f ListFilter) (*Event, error) {
	where, args := buildFilter(f)
	q := `SELECT id, tenant_id, source, authorizer_appid, info_type, msg_type, idempotency_key,
		raw_encrypted, payload, process_status, process_error, received_at
		FROM callback_event` + where + " AND id=?"

	var e Event
	var raw sql.NullString
	err := r.db.QueryRowContext(ctx, q, append(args, id)...).Scan(
		&e.ID, &e.TenantID, &e.Source, &e.AuthorizerAppID, &e.InfoType, &e.MsgType, &e.IdempotencyKey,
		&raw, &e.Payload, &e.ProcessStatus, &e.ProcessError, &e.ReceivedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrEventNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("callback.Repository.GetByID(%d): %w", id, err)
	}
	e.RawEncrypted = raw.String
	return &e, nil
}
