package tokenaudit

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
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

const insertColumns = `(id, caller, caller_kind, client_ip, user_agent, token_kind,
	target_appid, ` + "`action`" + `, result_code, fail_reason, request_id, created_at)`

// rowPlaceholders 的问号个数必须与 insertColumns 的列数一致（12）。
const rowPlaceholders = `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`

// BatchInsert 一次落一批审计流水。空批直接返回，不打 DB。
//
// [重要] 逐条调 idgen.Next 取号，刻意不加 NextN/IncrBy。发号公式 offset+(raw-1)*step
// 一旦要支持批量就得在两处保持同步，是典型的容易写错处；当前量级下 Redis INCR
// 不是瓶颈。真成了瓶颈再加，Recorder 接口不用变。
//
// 整批一条 INSERT：审计是 append-only、无唯一键的表，不存在撞键要逐条分流的情形，
// 拆成 N 条 INSERT 只是白白多 N 次往返。
func (r *Repository) BatchInsert(ctx context.Context, recs []Record) error {
	if len(recs) == 0 {
		return nil
	}

	ids := make([]int64, len(recs))
	for i := range recs {
		id, err := r.ids.Next(ctx, "token_audit")
		if err != nil {
			return fmt.Errorf("tokenaudit.Repository.BatchInsert 取号: %w", err)
		}
		ids[i] = id
	}

	var sb strings.Builder
	sb.WriteString(`INSERT INTO token_audit ` + insertColumns + ` VALUES `)
	args := make([]any, 0, len(recs)*12)
	for i, rec := range recs {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(rowPlaceholders)
		args = append(args,
			ids[i],
			truncate(rec.Caller, maxCaller),
			rec.CallerKind,
			truncate(rec.ClientIP, maxClientIP),
			truncate(rec.UserAgent, maxUserAgent),
			rec.TokenKind,
			truncate(rec.TargetAppID, maxTargetAppID),
			rec.Action,
			rec.ResultCode,
			truncate(rec.FailReason, maxFailReason),
			truncate(rec.RequestID, maxRequestID),
			rec.CreatedAt,
		)
	}

	if _, err := r.db.ExecContext(ctx, sb.String(), args...); err != nil {
		return fmt.Errorf("tokenaudit.Repository.BatchInsert(%d 条): %w", len(recs), err)
	}
	return nil
}

// truncate 按字符数截断。
//
// 必须按 rune 而非 byte 切：User-Agent 与失败描述含中文，按字节切会在多字节字符
// 中间断开，产生非法 UTF-8 会被严格模式的 MySQL 拒收——而那会让整批审计一起丢掉。
func truncate(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes])
}

// buildFilter 把 ListFilter 翻译成 WHERE 子句与参数。
//
// List 与 CountByFilter 共用它：参数顺序若与占位符 ? 对不上，两个方法会一起静默
// 返回错误数据，且互相对不出来。单测专盯这一点。
func buildFilter(f ListFilter) (string, []any) {
	where := " WHERE 1=1"
	args := make([]any, 0, 7)
	if f.Caller != "" {
		where += " AND caller = ?"
		args = append(args, f.Caller)
	}
	if f.TargetAppID != "" {
		where += " AND target_appid = ?"
		args = append(args, f.TargetAppID)
	}
	if f.TokenKind != nil {
		where += " AND token_kind = ?"
		args = append(args, *f.TokenKind)
	}
	if f.Action != nil {
		where += " AND `action` = ?"
		args = append(args, *f.Action)
	}
	if f.OnlyFailed != nil {
		if *f.OnlyFailed {
			where += " AND result_code <> 0"
		} else {
			where += " AND result_code = 0"
		}
	}
	// 时间条件放最后：它们命中 idx_token_audit_created，而前面几个维度都没有索引。
	// 顺序不影响优化器选择，但读 EXPLAIN 时条件与索引挨着更容易对上。
	if !f.Start.IsZero() {
		where += " AND created_at >= ?"
		args = append(args, f.Start)
	}
	if !f.End.IsZero() {
		where += " AND created_at < ?"
		args = append(args, f.End)
	}
	return where, args
}

const listColumns = `id, caller, caller_kind, client_ip, user_agent, token_kind,
	target_appid, ` + "`action`" + `, result_code, fail_reason, request_id, created_at`

// listRow 是列表返回的一行，比 Record 多一个 id（Record 是写入侧的形状，不带 id）。
type listRow struct {
	ID int64
	Record
}

// Item 是列表查询的返回单元。
type Item = listRow

// List 按条件分页查询流水。
//
// 排序用 created_at 而非 id：主键由 Redis INCR 生成，不保证连续或单调，
// 补号或跨实例后按 id 排会错序。同一毫秒内的先后由 id 兜底，保证分页稳定
// ——纯 created_at 排序在高并发下会出现同值行在相邻页重复或漏出。
func (r *Repository) List(ctx context.Context, f ListFilter) ([]*Item, error) {
	where, args := buildFilter(f)
	q := `SELECT ` + listColumns + ` FROM token_audit` + where +
		` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`
	args = append(args, f.Limit, f.Offset)

	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("tokenaudit.Repository.List: %w", err)
	}
	defer rows.Close() //nolint:errcheck // 只读游标

	var out []*Item
	for rows.Next() {
		var it Item
		if err := rows.Scan(&it.ID, &it.Caller, &it.CallerKind, &it.ClientIP, &it.UserAgent,
			&it.TokenKind, &it.TargetAppID, &it.Action, &it.ResultCode, &it.FailReason,
			&it.RequestID, &it.CreatedAt); err != nil {
			return nil, fmt.Errorf("tokenaudit.Repository.List 扫描: %w", err)
		}
		out = append(out, &it)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tokenaudit.Repository.List 遍历: %w", err)
	}
	return out, nil
}

// CountByFilter 返回符合条件的总条数，供分页显示。
func (r *Repository) CountByFilter(ctx context.Context, f ListFilter) (int, error) {
	where, args := buildFilter(f)

	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM token_audit`+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("tokenaudit.Repository.CountByFilter: %w", err)
	}
	return n, nil
}

// Prune 删除 before 之前的流水，分批进行。
//
// 返回已删条数与 truncated（true = 触及 maxRows 上限还没删完，下次再调接着删）。
//
// [重要] 分批而非一条 DELETE 删光：这是全库最大的表，一次性删 30 天前的全部数据会
// 长时间持锁。每批一条独立语句（各自隐式事务），中途失败时已删的批次不回滚——
// 按时间删本就是幂等的，重跑一次即可。
//
// [重要] 这里用 RowsAffected 是安全的，与数据库规范禁止的那种用法不是一回事：
// 规范禁的是拿它判断「行是否存在」（驱动返回已变更而非已匹配行数，原值写入得 0 会
// 误报不存在）。DELETE 的已变更行数就是已删除行数，不存在该歧义。
func (r *Repository) Prune(ctx context.Context, before time.Time, batchSize, maxRows int) (int, bool, error) {
	const q = `DELETE FROM token_audit WHERE created_at < ? LIMIT ?`

	deleted := 0
	for deleted < maxRows {
		batch := batchSize
		if remain := maxRows - deleted; remain < batch {
			batch = remain
		}

		res, err := r.db.ExecContext(ctx, q, before, batch)
		if err != nil {
			return deleted, false, fmt.Errorf("tokenaudit.Repository.Prune(已删 %d 条): %w", deleted, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return deleted, false, fmt.Errorf("tokenaudit.Repository.Prune 取影响行数: %w", err)
		}
		deleted += int(n)
		// 不足一批说明已经删干净了，再来一轮只是白打一次 DB。
		if int(n) < batch {
			return deleted, false, nil
		}
	}
	return deleted, true, nil
}
