package oauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

// apiTokenInfoTTL is the Expiration reported for personal API tokens, which do not expire: they are
// checked again on every request.
const apiTokenInfoTTL = time.Hour

// legacyAPIPrefix starts the personal API tokens created before the rename to Readmark. They do
// not expire, so they stay valid. Old access tokens need nothing: the client refreshes them.
const legacyAPIPrefix = "hub_pat_"

func (s *Server) Verifier() auth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		switch {
		case strings.HasPrefix(token, accessPrefix):
			return s.verifyAccess(ctx, token)
		case strings.HasPrefix(token, apiPrefix), strings.HasPrefix(token, legacyAPIPrefix):
			return s.verifyAPIToken(ctx, token)
		}
		return nil, auth.ErrInvalidToken
	}
}

func (s *Server) verifyAccess(ctx context.Context, token string) (*auth.TokenInfo, error) {
	var (
		clientID         string
		tenantID, userID uuid.UUID
		scopes           []string
		expires          time.Time
	)
	err := s.pool.QueryRow(ctx, `SELECT client_id, tenant_id, user_id, scopes, expires_at FROM oauth_tokens
		WHERE access_hash = $1 AND revoked_at IS NULL AND expires_at > $2`, hashToken(token), time.Now()).
		Scan(&clientID, &tenantID, &userID, &scopes, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, auth.ErrInvalidToken
	}
	if err != nil {
		return nil, fmt.Errorf("oauth: verify token: %w", err)
	}
	info := NewTokenInfo(tenantID, scopes, expires)
	info.UserID = userID.String()
	return info, nil
}

func (s *Server) verifyAPIToken(ctx context.Context, token string) (*auth.TokenInfo, error) {
	var (
		id, tenantID uuid.UUID
		userID       *uuid.UUID
		scopes       []string
	)
	// Updating last_used_at at most once a minute keeps hot tokens from writing on every request.
	err := s.pool.QueryRow(ctx, `WITH t AS (
			SELECT id, tenant_id, user_id, scopes FROM api_tokens WHERE hash = $1 AND revoked_at IS NULL
		), touch AS (
			UPDATE api_tokens SET last_used_at = $2 FROM t
			WHERE api_tokens.id = t.id AND (last_used_at IS NULL OR last_used_at < $2::timestamptz - interval '1 minute')
		)
		SELECT id, tenant_id, user_id, scopes FROM t`, hashToken(token), time.Now()).
		Scan(&id, &tenantID, &userID, &scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, auth.ErrInvalidToken
	}
	if err != nil {
		return nil, fmt.Errorf("oauth: verify api token: %w", err)
	}
	info := NewTokenInfo(tenantID, scopes, time.Now().Add(apiTokenInfoTTL))
	if userID != nil {
		info.UserID = userID.String()
	}
	return info, nil
}

func NewTokenInfo(tenantID uuid.UUID, scopes []string, expires time.Time) *auth.TokenInfo {
	return &auth.TokenInfo{Scopes: scopes, Expiration: expires, Extra: map[string]any{tenantIDKey: tenantID.String()}}
}

func TenantID(info *auth.TokenInfo) (uuid.UUID, bool) {
	if info == nil {
		return uuid.Nil, false
	}
	s, _ := info.Extra[tenantIDKey].(string)
	id, err := uuid.Parse(s)
	return id, err == nil && id != uuid.Nil
}
