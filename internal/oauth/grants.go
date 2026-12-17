package oauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrNotFound is returned when a grant or API token does not exist for the tenant or is already
// revoked.
var ErrNotFound = errors.New("oauth: not found")

// Grant is an MCP client the tenant connected with OAuth.
type Grant struct {
	// ID identifies the grant (the token family) for RevokeGrant.
	ID         uuid.UUID
	ClientID   string
	ClientName string
	Scopes     []string
	CreatedAt  time.Time
	// LastRefreshedAt is when the current token pair was issued.
	LastRefreshedAt time.Time
}

// ListGrants returns the tenant's active grants, newest first. A grant is active while its current
// refresh token is unused, unrevoked and unexpired.
func (s *Server) ListGrants(ctx context.Context, tenantID uuid.UUID) ([]Grant, error) {
	rows, err := s.pool.Query(ctx, `SELECT t.family_id, t.client_id, c.name, t.scopes, t.granted_at, t.created_at
		FROM oauth_tokens t JOIN oauth_clients c ON c.client_id = t.client_id
		WHERE t.tenant_id = $1 AND t.revoked_at IS NULL AND t.refresh_used_at IS NULL AND t.refresh_expires_at > $2
		ORDER BY t.granted_at DESC`, tenantID, s.now())
	if err != nil {
		return nil, fmt.Errorf("oauth: list grants: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Grant, error) {
		var g Grant
		err := row.Scan(&g.ID, &g.ClientID, &g.ClientName, &g.Scopes, &g.CreatedAt, &g.LastRefreshedAt)
		return g, err
	})
}

// RevokeGrant revokes every token of the tenant's grant id.
func (s *Server) RevokeGrant(ctx context.Context, tenantID, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `UPDATE oauth_tokens SET revoked_at = now()
		WHERE tenant_id = $1 AND family_id = $2 AND revoked_at IS NULL`, tenantID, id)
	if err != nil {
		return fmt.Errorf("oauth: revoke grant: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// APIToken is a personal API token, without its secret.
type APIToken struct {
	ID         uuid.UUID
	Name       string
	Scopes     []string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// CreateAPIToken creates a personal API token for the tenant and returns it with its plaintext,
// which is not stored and cannot be shown again. userID may be uuid.Nil.
func (s *Server) CreateAPIToken(ctx context.Context, tenantID, userID uuid.UUID, name string, scopes []string) (APIToken, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxClientNameLen || strings.ContainsFunc(name, isControl) {
		return APIToken{}, "", errors.New("oauth: token name must have 1 to 100 characters")
	}
	scopes, err := normalizeScopes(scopes)
	if err != nil {
		return APIToken{}, "", fmt.Errorf("oauth: %w", err)
	}
	if len(scopes) == 0 {
		scopes = []string{ScopeRead}
	}
	var user any
	if userID != uuid.Nil {
		user = userID
	}
	plain := newToken(apiPrefix)
	t := APIToken{Name: name, Scopes: scopes}
	err = s.pool.QueryRow(ctx, `INSERT INTO api_tokens (hash, tenant_id, user_id, name, scopes)
		VALUES ($1, $2, $3, $4, $5) RETURNING id, created_at`,
		hashToken(plain), tenantID, user, name, scopes).Scan(&t.ID, &t.CreatedAt)
	if err != nil {
		return APIToken{}, "", fmt.Errorf("oauth: create api token: %w", err)
	}
	return t, plain, nil
}

// ListAPITokens returns the tenant's unrevoked API tokens, newest first.
func (s *Server) ListAPITokens(ctx context.Context, tenantID uuid.UUID) ([]APIToken, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, scopes, created_at, last_used_at FROM api_tokens
		WHERE tenant_id = $1 AND revoked_at IS NULL ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("oauth: list api tokens: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (APIToken, error) {
		var t APIToken
		err := row.Scan(&t.ID, &t.Name, &t.Scopes, &t.CreatedAt, &t.LastUsedAt)
		return t, err
	})
}

// RevokeAPIToken revokes the tenant's API token id.
func (s *Server) RevokeAPIToken(ctx context.Context, tenantID, id uuid.UUID) error {
	tag, err := s.pool.Exec(ctx, `UPDATE api_tokens SET revoked_at = now()
		WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL`, tenantID, id)
	if err != nil {
		return fmt.Errorf("oauth: revoke api token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// UnusedClientTTL is how long a registered client without any code or token is kept.
const UnusedClientTTL = 24 * time.Hour

// Cleanup deletes expired authorization codes, token pairs whose refresh token expired, web
// sessions past their expiry, and clients registered more than UnusedClientTTL ago that have no
// code or token left (registrations nobody completed, or whose grants all expired). Run it
// periodically.
func (s *Server) Cleanup(ctx context.Context) error {
	now := s.now()
	for _, q := range []string{
		"DELETE FROM oauth_codes WHERE expires_at < $1::timestamptz - interval '1 day'",
		"DELETE FROM oauth_tokens WHERE refresh_expires_at < $1",
		"DELETE FROM web_sessions WHERE expires_at < $1",
		`DELETE FROM oauth_clients c WHERE c.created_at < $1::timestamptz - interval '` +
			fmt.Sprintf("%d seconds", int(UnusedClientTTL.Seconds())) + `'
			AND NOT EXISTS (SELECT 1 FROM oauth_codes WHERE client_id = c.client_id)
			AND NOT EXISTS (SELECT 1 FROM oauth_tokens WHERE client_id = c.client_id)`,
	} {
		if _, err := s.pool.Exec(ctx, q, now); err != nil {
			return fmt.Errorf("oauth: cleanup: %w", err)
		}
	}
	return nil
}
