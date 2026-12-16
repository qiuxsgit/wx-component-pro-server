package mcp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/pkg/idgen"
)

const tokenColumns = `id,label,fingerprint,permissions,ver,created_by,created_at,expires_at,last_used_at,revoked_at`

type TokenRepository struct {
	db  *sql.DB
	ids *idgen.Generator
}

func NewTokenRepository(db *sql.DB, ids *idgen.Generator) *TokenRepository {
	return &TokenRepository{db: db, ids: ids}
}

func scanToken(row interface{ Scan(...any) error }, now time.Time) (TokenView, error) {
	var item TokenView
	err := row.Scan(&item.ID, &item.Label, &item.Fingerprint, &item.Permissions, &item.Version, &item.CreatedBy, &item.CreatedAt, &item.ExpiresAt, &item.LastUsedAt, &item.RevokedAt)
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
	var id int64
	err := r.ids.Insert(ctx, "mcp_tokens", func(next int64) error {
		id = next
		res, err := r.db.ExecContext(ctx, `INSERT INTO mcp_tokens(id,token_hash,label,fingerprint,permissions,created_by,created_at,expires_at,updated_at)
SELECT ?,?,?,?,?,id,?,?,? FROM admin_user WHERE id=? AND status=1 AND role IN ('owner','admin')`, id, hash[:], in.Label, tokenFingerprint(hash), *in.Permissions, now, in.ExpiresAt, now, owner)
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
	return TokenView{ID: id, Label: in.Label, Fingerprint: tokenFingerprint(hash), Permissions: *in.Permissions, Version: 1, CreatedBy: owner, CreatedAt: now, ExpiresAt: in.ExpiresAt, Status: "active"}, nil
}

func (r *TokenRepository) list(ctx context.Context, now time.Time) ([]TokenView, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+tokenColumns+` FROM mcp_tokens ORDER BY created_at DESC,id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // Read-only cursor.
	items := []TokenView{}
	for rows.Next() {
		item, err := scanToken(rows, now)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (r *TokenRepository) revoke(ctx context.Context, id, version int64, now time.Time) (TokenView, error) {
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
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET ver=ver+1,revoked_at=?,updated_at=? WHERE id=?`, now, now, id); err != nil {
		return TokenView{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenView{}, err
	}
	item.Version++
	item.RevokedAt = &now
	item.Status = "revoked"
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
	err = tx.QueryRowContext(ctx, `SELECT t.id,t.created_by,t.permissions FROM mcp_tokens t JOIN admin_user a ON a.id=t.created_by
WHERE t.token_hash=? AND t.revoked_at IS NULL AND (t.expires_at IS NULL OR t.expires_at>?) AND a.status=1 AND a.role IN ('owner','admin') FOR UPDATE`, hash[:], now).Scan(&id, &identity.OwnerID, &identity.Permissions)
	if errors.Is(err, sql.ErrNoRows) {
		return TokenIdentity{}, ErrUnauthenticated
	}
	if err != nil {
		return TokenIdentity{}, err
	}
	if !validPermissions(identity.Permissions) {
		return TokenIdentity{}, ErrUnauthenticated
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET last_used_at=GREATEST(COALESCE(last_used_at,?),?) WHERE id=?`, now, now, id); err != nil {
		return TokenIdentity{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenIdentity{}, err
	}
	identity.TokenID = strconv.FormatInt(id, 10)
	return identity, nil
}
