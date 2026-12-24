package mcp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-common/idgen"
	"gitee.com/qiuxsgit/wx-component-pro-server/internal/mcpgrant"
)

const tokenColumns = `id,label,fingerprint,ver,created_by,created_at,expires_at,last_used_at,revoked_at`

type TokenRepository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewTokenRepository(db *sql.DB, ids *idgen.Generator) *TokenRepository {
	return &TokenRepository{db: db, ids: ids}
}

func scanToken(row interface{ Scan(...any) error }, now time.Time) (TokenView, error) {
	var item TokenView
	err := row.Scan(&item.ID, &item.Label, &item.Fingerprint, &item.Version, &item.CreatedBy, &item.CreatedAt, &item.ExpiresAt, &item.LastUsedAt, &item.RevokedAt)
	if err != nil {
		return TokenView{}, err
	}
	switch {
	case item.RevokedAt != nil:
		item.Status = "revoked"
	case item.ExpiresAt != nil && !item.ExpiresAt.After(now):
		item.Status = "expired"
	default:
		item.Status = "active"
	}
	return item, nil
}

func (r *TokenRepository) issue(ctx context.Context, owner int64, in TokenInput, hash [32]byte, now time.Time) (TokenView, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return TokenView{}, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit ends the transaction.
	var id int64
	err = r.ids.Insert(ctx, "mcp_tokens", func(next int64) error {
		id = next
		res, err := tx.ExecContext(ctx, `INSERT INTO mcp_tokens(id,token_hash,label,fingerprint,created_by,created_at,expires_at,updated_at)
SELECT ?,?,?,?,id,?,?,? FROM admin_user WHERE id=? AND status=1 AND role IN ('owner','admin')`, id, hash[:], in.Label, tokenFingerprint(hash), now, in.ExpiresAt, now, owner)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrUnauthenticated
		}
		return nil
	})
	if err != nil {
		return TokenView{}, fmt.Errorf("mcp issue token: %w", err)
	}
	if err := mcpgrant.SaveFeatures(ctx, tx, r.ids, mcpgrant.Platform, id, in.Permissions); err != nil {
		return TokenView{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenView{}, err
	}
	return TokenView{ID: id, Label: in.Label, Fingerprint: tokenFingerprint(hash), Permissions: in.Permissions, Version: 1, CreatedBy: owner, CreatedAt: now, ExpiresAt: in.ExpiresAt, Status: "active"}, nil
}

func (r *TokenRepository) list(ctx context.Context, now time.Time) ([]TokenView, error) {
	return r.listPage(ctx, now, 0, 0)
}

func (r *TokenRepository) listPage(ctx context.Context, now time.Time, limit, offset int) ([]TokenView, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck // Read-only snapshot.
	query := `SELECT ` + tokenColumns + ` FROM mcp_tokens ORDER BY created_at DESC,id DESC`
	var args []any
	if limit > 0 {
		query += " LIMIT ? OFFSET ?"
		args = []any{limit, offset}
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	items := []TokenView{}
	var ids []int64
	for rows.Next() {
		item, err := scanToken(rows, now)
		if err != nil {
			return nil, err
		}
		ids = append(ids, item.ID)
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	grants, err := mcpgrant.Features(ctx, tx, mcpgrant.Platform, ids)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].Permissions = grants[items[i].ID]
	}
	return items, nil
}

func (r *TokenRepository) change(ctx context.Context, id, version int64, permissions []string, now time.Time) (TokenView, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return TokenView{}, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit ends the transaction.
	item, err := scanToken(tx.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM mcp_tokens WHERE id=? FOR UPDATE`, id), now)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenView{}, ErrTokenNotFound
	}
	if err != nil {
		return TokenView{}, err
	}
	if item.Version != version || item.RevokedAt != nil {
		return TokenView{}, ErrTokenChanged
	}
	if permissions == nil {
		grants, err := mcpgrant.Features(ctx, tx, mcpgrant.Platform, []int64{id})
		if err != nil {
			return TokenView{}, err
		}
		item.Permissions = grants[id]
		item.RevokedAt = &now
		item.Status = "revoked"
	} else {
		if item.Status != "active" {
			return TokenView{}, ErrTokenChanged
		}
		if err := mcpgrant.SaveFeatures(ctx, tx, r.ids, mcpgrant.Platform, id, permissions); err != nil {
			return TokenView{}, err
		}
		item.Permissions = permissions
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET ver=ver+1,revoked_at=?,updated_at=? WHERE id=?`, item.RevokedAt, now, id); err != nil {
		return TokenView{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenView{}, err
	}
	item.Version++
	return item, nil
}

func (r *TokenRepository) authenticate(ctx context.Context, hash [32]byte, now time.Time) (TokenIdentity, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return TokenIdentity{}, err
	}
	defer tx.Rollback() //nolint:errcheck // Commit ends the transaction.
	var id int64
	var identity TokenIdentity
	err = tx.QueryRowContext(ctx, `SELECT t.id,t.created_by,t.ver FROM mcp_tokens t JOIN admin_user a ON a.id=t.created_by
WHERE t.token_hash=? AND t.revoked_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>?) AND a.status=1 AND a.role IN ('owner','admin') FOR UPDATE`, hash[:], now).Scan(&id, &identity.OwnerID, &identity.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenIdentity{}, ErrUnauthenticated
	}
	if err != nil {
		return TokenIdentity{}, err
	}
	grants, err := mcpgrant.Features(ctx, tx, mcpgrant.Platform, []int64{id})
	if err != nil {
		return TokenIdentity{}, err
	}
	identity.Permissions = grants[id]
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET last_used_at=GREATEST(COALESCE(last_used_at,?),?) WHERE id=?`, now, now, id); err != nil {
		return TokenIdentity{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenIdentity{}, err
	}
	identity.TokenID = strconv.FormatInt(id, 10)
	return identity, nil
}
