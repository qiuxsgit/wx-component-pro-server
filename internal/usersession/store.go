// Package usersession 管理租户用户会话。
package usersession

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"gitee.com/qiuxsgit/wx-component-pro-server/internal/cache"
)

// TTL 是用户会话的滑动有效期。
const TTL = 7 * 24 * time.Hour

const (
	keyPrefix   = "wxcp:usess:"
	indexPrefix = "wxcp:usess:idx:"
	idBytes     = 32
	tagBytes    = sha256.Size
)

// ErrNoSession 表示会话不存在或已过期。
var ErrNoSession = errors.New("usersession: 会话不存在或已过期")

// Store 按会话 ID 保存账号，并维护账号的会话索引。
type Store struct {
	mc cache.Cache
}

// NewStore 构造租户用户会话存储。
func NewStore(mc cache.Cache) *Store {
	return &Store{mc: mc}
}

// Create 为账号创建会话，返回随机会话 ID。
func (s *Store) Create(ctx context.Context, accountID int64, passwordHash string) (string, error) {
	var nonce [idBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("usersession.Create 取随机 ID: %w", err)
	}
	randomID := hex.EncodeToString(nonce[:])
	id := randomID + credentialTag(randomID, passwordHash)
	subject := strconv.FormatInt(accountID, 10)
	if err := s.mc.SetIndexed(ctx, keyPrefix+id, indexPrefix+subject, subject, TTL); err != nil {
		return "", fmt.Errorf("usersession.Create: %w", err)
	}
	return id, nil
}

// Resolve 返回会话对应的账号 ID，同时续期。
func (s *Store) Resolve(ctx context.Context, id string) (int64, error) {
	if !validID(id) {
		return 0, ErrNoSession
	}
	subject, ok, err := s.mc.GetIndexed(ctx, keyPrefix+id, indexPrefix, TTL)
	if err != nil {
		return 0, fmt.Errorf("usersession.Resolve: %w", err)
	}
	if !ok {
		return 0, ErrNoSession
	}
	accountID, err := strconv.ParseInt(subject, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("usersession.Resolve 解析账号 ID: %w", err)
	}
	return accountID, nil
}

// Destroy 立即销毁单个会话。
func (s *Store) Destroy(ctx context.Context, id string) error {
	if !validID(id) {
		return nil
	}
	if err := s.mc.DelIndexed(ctx, keyPrefix+id, indexPrefix); err != nil {
		return fmt.Errorf("usersession.Destroy: %w", err)
	}
	return nil
}

// DestroyAll 立即销毁账号的所有会话。
func (s *Store) DestroyAll(ctx context.Context, accountID int64) error {
	if err := s.mc.DelIndex(ctx, indexPrefix+strconv.FormatInt(accountID, 10)); err != nil {
		return fmt.Errorf("usersession.DestroyAll: %w", err)
	}
	return nil
}

func validID(id string) bool {
	if len(id) != hex.EncodedLen(idBytes+tagBytes) {
		return false
	}
	var decoded [idBytes + tagBytes]byte
	_, err := hex.Decode(decoded[:], []byte(id))
	return err == nil
}

// MatchesCredential binds a Redis session to the password hash read from MySQL.
// A password update invalidates old IDs even during a Redis cleanup failure.
func MatchesCredential(id, passwordHash string) bool {
	if len(id) != hex.EncodedLen(idBytes+tagBytes) {
		return false
	}
	randomID, tag := id[:hex.EncodedLen(idBytes)], id[hex.EncodedLen(idBytes):]
	return hmac.Equal([]byte(tag), []byte(credentialTag(randomID, passwordHash)))
}

func credentialTag(randomID, passwordHash string) string {
	mac := hmac.New(sha256.New, []byte(passwordHash))
	_, _ = mac.Write([]byte(randomID))
	return hex.EncodeToString(mac.Sum(nil))
}
