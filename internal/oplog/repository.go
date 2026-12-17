package oplog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

type Repository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewRepository(db *sql.DB, ids *idgen.Generator) *Repository {
	return &Repository{db: db, ids: ids}
}

const columns = `id, actor_type, actor_id, actor_name, tenant_id, authorizer_appid,
	action, detail, result, error_code, request_id, ip, created_at`

// Append 分配主键并追加操作日志。
func (r *Repository) Append(ctx context.Context, rec Record) error {
	return r.appendTo(ctx, r.db, rec)
}

func (r *Repository) AppendTx(ctx context.Context, tx *sql.Tx, rec Record) error {
	return r.appendTo(ctx, tx, rec)
}

func (r *Repository) appendTo(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, rec Record) error {
	var detail []byte
	if rec.Detail != nil {
		var err error
		detail, err = json.Marshal(rec.Detail)
		if err != nil {
			return fmt.Errorf("oplog.Append detail: %w", err)
		}
	}
	// 请求 ID 可以来自客户端的头部，截断到列宽避免丢失整条审计。
	requestID := rec.RequestID
	if runes := []rune(requestID); len(runes) > 64 {
		requestID = string(runes[:64])
	}
	return r.ids.Insert(ctx, "operation_log", func(id int64) error {
		_, err := db.ExecContext(ctx, `INSERT INTO operation_log (`+columns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, rec.Actor.Type, rec.Actor.ID, rec.Actor.Name, rec.Target.TenantID, rec.Target.AppID,
			rec.Action, detail, rec.Result, rec.ErrorCode, requestID, rec.IP, rec.CreatedAt.Local())
		return err
	})
}

// List 按租户和筛选条件返回一页日志，以及符合条件的总条数。
func (r *Repository) List(ctx context.Context, tenantID int64, f Filter) ([]Record, int, error) {
	where := ` WHERE tenant_id = ?`
	args := []any{tenantID}
	if f.ActorType != 0 {
		where += ` AND actor_type = ?`
		args = append(args, f.ActorType)
	}
	if f.ActorID != 0 {
		where += ` AND actor_id = ?`
		args = append(args, f.ActorID)
	}
	if f.AppID != "" {
		where += ` AND authorizer_appid = ?`
		args = append(args, f.AppID)
	}
	if !f.From.IsZero() {
		where += ` AND created_at >= ?`
		args = append(args, f.From.Local())
	}
	if !f.To.IsZero() {
		where += ` AND created_at <= ?`
		args = append(args, f.To.Local())
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM operation_log`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("oplog.List count: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+columns+` FROM operation_log`+where+
		` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("oplog.List query: %w", err)
	}
	defer rows.Close() //nolint:errcheck // 只读游标
	result := make([]Record, 0)
	for rows.Next() {
		var rec Record
		var detail []byte
		if err := rows.Scan(&rec.ID, &rec.Actor.Type, &rec.Actor.ID, &rec.Actor.Name, &rec.Target.TenantID, &rec.Target.AppID,
			&rec.Action, &detail, &rec.Result, &rec.ErrorCode, &rec.RequestID, &rec.IP, &rec.CreatedAt); err != nil {
			return nil, 0, fmt.Errorf("oplog.List scan: %w", err)
		}
		if detail != nil {
			if err := json.Unmarshal(detail, &rec.Detail); err != nil {
				return nil, 0, fmt.Errorf("oplog.List detail: %w", err)
			}
		}
		result = append(result, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("oplog.List rows: %w", err)
	}
	return result, total, nil
}
