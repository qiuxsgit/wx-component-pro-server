package mcp

import (
	"context"
	"crypto/sha256"
	"time"
)

type tokenStore interface {
	issue(context.Context, int64, TokenInput, [32]byte, time.Time) (TokenView, error)
	list(context.Context, time.Time) ([]TokenView, error)
	change(context.Context, int64, int64, []string, time.Time) (TokenView, error)
	authenticate(context.Context, [32]byte, time.Time) (TokenIdentity, error)
}

type TokenService struct {
	store tokenStore
	now   func() time.Time
}

func NewTokenService(repo *TokenRepository) *TokenService {
	return &TokenService{store: repo, now: time.Now}
}

func (s *TokenService) IssueToken(ctx context.Context, owner int64, input TokenInput) (IssuedToken, error) {
	now := s.now().UTC().Truncate(time.Microsecond)
	in, err := normalizeTokenInput(input, now)
	if err != nil || owner <= 0 {
		return IssuedToken{}, ErrTokenInput
	}
	secret, hash, err := newTokenSecret()
	if err != nil {
		return IssuedToken{}, err
	}
	view, err := s.store.issue(ctx, owner, in, hash, now)
	if err != nil {
		return IssuedToken{}, err
	}
	return IssuedToken{TokenView: view, Secret: secret}, nil
}

func (s *TokenService) ListTokens(ctx context.Context) ([]TokenView, error) {
	return s.store.list(ctx, s.now().UTC().Truncate(time.Microsecond))
}

func (s *TokenService) RevokeToken(ctx context.Context, id, version int64) (TokenView, error) {
	if id <= 0 || version <= 0 {
		return TokenView{}, ErrTokenInput
	}
	return s.store.change(ctx, id, version, nil, s.now().UTC().Truncate(time.Microsecond))
}

func (s *TokenService) Authenticate(ctx context.Context, secret string) (TokenIdentity, error) {
	if !validTokenSecret(secret) {
		return TokenIdentity{}, ErrUnauthenticated
	}
	return s.store.authenticate(ctx, sha256.Sum256([]byte(secret)), s.now().UTC().Truncate(time.Microsecond))
}

func (s *TokenService) UpdateToken(ctx context.Context, id, version int64, permissions []string) (TokenView, error) {
	if id <= 0 || version <= 0 || permissions == nil || !validPermissions(permissions) {
		return TokenView{}, ErrTokenInput
	}
	return s.store.change(ctx, id, version, permissions, s.now().UTC().Truncate(time.Microsecond))
}
