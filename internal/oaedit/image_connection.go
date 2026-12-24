package oaedit

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
)

var ErrImageConnectionChanged = errors.New("生图连接已变更，原图片任务需要核对")

// ReconnectImage restores only the original provider credentials. Model and price
// settings come from the job snapshot even if the selection has since changed.
func (r *ModelRepository) ReconnectImage(ctx context.Context, m SelectedImageModel, digest []byte) (SelectedImageModel, error) {
	var base, encrypted string
	err := r.db.QueryRowContext(ctx, "SELECT base_url,key_enc FROM oa_ai_provider WHERE id=?", m.ProviderID).Scan(&base, &encrypted)
	if errors.Is(err, sql.ErrNoRows) || err == nil && base != m.BaseURL {
		return SelectedImageModel{}, ErrImageConnectionChanged
	}
	if err != nil {
		return SelectedImageModel{}, err
	}
	restored, err := r.connectImage(m, encrypted)
	if err != nil {
		return SelectedImageModel{}, err
	}
	hash := sha256.Sum256([]byte(restored.Key))
	if subtle.ConstantTimeCompare(hash[:], digest) != 1 {
		return SelectedImageModel{}, ErrImageConnectionChanged
	}
	return restored, nil
}
