package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MCPReadPermission   uint32 = 1
	MCPWritePermission  uint32 = 2
	MCPDeletePermission uint32 = 4
	knownPermissions           = MCPReadPermission | MCPWritePermission | MCPDeletePermission
	tokenPrefix                = "wxcp_mcp_"
)

var (
	ErrUnauthenticated = errors.New("无效的 MCP 令牌")
	ErrTokenInput      = errors.New("请检查令牌名称、权限和过期时间")
	ErrTokenNotFound   = errors.New("MCP 令牌不存在")
	ErrTokenChanged    = errors.New("MCP 令牌已变更，请刷新后重试")
)

type TokenIdentity struct {
	TokenID     string
	OwnerID     int64
	Permissions uint32
}

type TokenAuthenticator interface {
	Authenticate(context.Context, string) (TokenIdentity, error)
}

type TokenInput struct {
	Label       string     `json:"label"`
	Permissions *uint32    `json:"permissions"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

type TokenView struct {
	ID          int64      `json:"id,string"`
	Label       string     `json:"label"`
	Fingerprint string     `json:"fingerprint"`
	Permissions uint32     `json:"permissions"`
	Version     int64      `json:"ver"`
	CreatedBy   int64      `json:"created_by,string"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
	LastUsedAt  *time.Time `json:"last_used_at"`
	RevokedAt   *time.Time `json:"revoked_at"`
	Status      string     `json:"status"`
}

type IssuedToken struct {
	TokenView
	Secret string `json:"secret"`
}

func newTokenSecret() (string, [32]byte, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", [32]byte{}, err
	}
	secret := tokenPrefix + base64.RawURLEncoding.EncodeToString(random[:])
	return secret, sha256.Sum256([]byte(secret)), nil
}

func validTokenSecret(secret string) bool {
	if len(secret) != len(tokenPrefix)+base64.RawURLEncoding.EncodedLen(32) || !strings.HasPrefix(secret, tokenPrefix) {
		return false
	}
	// The base64 decoder accepts CR/LF even in strict mode.
	if strings.ContainsAny(secret, "\r\n") {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(secret[len(tokenPrefix):])
	return err == nil && len(decoded) == 32
}

func tokenFingerprint(hash [32]byte) string { return hex.EncodeToString(hash[:4]) }

func validPermissions(mask uint32) bool { return mask&^knownPermissions == 0 }

func normalizeTokenInput(in TokenInput, now time.Time) (TokenInput, error) {
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" || !utf8.ValidString(in.Label) || utf8.RuneCountInString(in.Label) > 80 || in.Permissions == nil || !validPermissions(*in.Permissions) {
		return TokenInput{}, ErrTokenInput
	}
	if in.ExpiresAt != nil {
		expiry := in.ExpiresAt.UTC().Truncate(time.Microsecond)
		if !expiry.After(now) || expiry.Year() > 9999 {
			return TokenInput{}, ErrTokenInput
		}
		in.ExpiresAt = &expiry
	}
	return in, nil
}

func BearerToken(header http.Header) (string, error) {
	values := header.Values("Authorization")
	if len(values) != 1 {
		return "", ErrUnauthenticated
	}
	fields := strings.Fields(values[0])
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") || len(fields[1]) > 256 || strings.Contains(fields[1], ",") {
		return "", ErrUnauthenticated
	}
	return fields[1], nil
}
