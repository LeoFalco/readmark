package oauth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// grantError is a token endpoint error. Its changes (a revoked family) are still committed.
type grantError struct {
	code, desc string
}

func (e *grantError) Error() string { return e.code + ": " + e.desc }

var errInvalidGrant = func(desc string) error { return &grantError{"invalid_grant", desc} }

var codeVerifierRE = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func (s *Server) handleToken(w http.ResponseWriter, r *http.Request) {
	if cors(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid form body")
		return
	}
	clientID := formClientID(r)
	if clientID == "" {
		writeError(w, http.StatusUnauthorized, "invalid_client", "client_id is required")
		return
	}
	if res := r.PostForm.Get("resource"); res != "" && res != s.resource {
		writeError(w, http.StatusBadRequest, "invalid_target", "unknown resource")
		return
	}

	var resp *tokenResponse
	var err error
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		resp, err = s.exchangeCode(r.Context(), clientID, r.PostForm.Get("code"),
			r.PostForm.Get("redirect_uri"), r.PostForm.Get("code_verifier"), r.PostForm.Get("resource"))
	case "refresh_token":
		resp, err = s.refresh(r.Context(), clientID, r.PostForm.Get("refresh_token"), r.PostForm.Get("scope"))
	default:
		writeError(w, http.StatusBadRequest, "unsupported_grant_type", "")
		return
	}
	var ge *grantError
	if errors.As(err, &ge) {
		writeError(w, http.StatusBadRequest, ge.code, ge.desc)
		return
	}
	if err != nil {
		slog.Error("oauth: token", "err", err)
		writeError(w, http.StatusInternalServerError, "server_error", "")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// formClientID returns the client_id of the form, or of HTTP Basic authentication (whose secret is
// ignored: clients are public).
func formClientID(r *http.Request) string {
	if id := r.PostForm.Get("client_id"); id != "" {
		return id
	}
	if id, _, ok := r.BasicAuth(); ok {
		return id
	}
	return ""
}

// inTx runs fn in a transaction that commits even when fn returns a *grantError, so revocations
// made while rejecting a request stick.
func (s *Server) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	ferr := fn(tx)
	var ge *grantError
	if ferr != nil && !errors.As(ferr, &ge) {
		return ferr
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	return ferr
}

func (s *Server) exchangeCode(ctx context.Context, clientID, code, redirectURI, verifier, resource string) (*tokenResponse, error) {
	if code == "" || verifier == "" || redirectURI == "" {
		return nil, &grantError{"invalid_request", "code, redirect_uri and code_verifier are required"}
	}
	var resp *tokenResponse
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var (
			c         grant
			challenge string
			codeURI   string
			expires   time.Time
			used      bool
			family    *uuid.UUID
			codeRes   *string
		)
		err := tx.QueryRow(ctx, `SELECT client_id, tenant_id, user_id, redirect_uri, code_challenge, scopes,
				expires_at, used, family_id, resource
			FROM oauth_codes WHERE hash = $1 FOR UPDATE`, hashToken(code)).
			Scan(&c.clientID, &c.tenantID, &c.userID, &codeURI, &challenge, &c.scopes, &expires, &used, &family, &codeRes)
		if errors.Is(err, pgx.ErrNoRows) {
			return errInvalidGrant("unknown authorization code")
		}
		if err != nil {
			return err
		}
		if used {
			// A replayed code: revoke what it issued (OAuth 2.1 section 4.1.3).
			if family != nil {
				if err := revokeFamily(ctx, tx, *family); err != nil {
					return err
				}
			}
			return errInvalidGrant("authorization code already used")
		}
		// The code is single use, whatever the outcome below.
		if _, err := tx.Exec(ctx, "UPDATE oauth_codes SET used = true WHERE hash = $1", hashToken(code)); err != nil {
			return err
		}
		if s.now().After(expires) {
			return errInvalidGrant("authorization code expired")
		}
		if c.clientID != clientID {
			return errInvalidGrant("authorization code was issued to another client")
		}
		if codeURI != redirectURI {
			return errInvalidGrant("redirect_uri does not match")
		}
		// RFC 8707: a token request naming a resource must name the one the code was issued for.
		if codeRes != nil && resource != "" && *codeRes != resource {
			return &grantError{"invalid_target", "resource does not match the authorization request"}
		}
		if !codeVerifierRE.MatchString(verifier) || !verifyPKCE(verifier, challenge) {
			return errInvalidGrant("code_verifier does not match")
		}
		c.familyID = uuid.New()
		c.grantedAt = s.now()
		resp, err = s.issue(ctx, tx, c)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE oauth_codes SET family_id = $2 WHERE hash = $1", hashToken(code), c.familyID)
		return err
	})
	return resp, err
}

func verifyPKCE(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(want), []byte(challenge)) == 1
}

func (s *Server) refresh(ctx context.Context, clientID, refreshToken, scope string) (*tokenResponse, error) {
	if refreshToken == "" {
		return nil, &grantError{"invalid_request", "refresh_token is required"}
	}
	var resp *tokenResponse
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var (
			c                grant
			id               uuid.UUID
			refreshExpires   time.Time
			usedAt, revoked  *time.Time
			refreshTokenHash = hashToken(refreshToken)
		)
		err := tx.QueryRow(ctx, `SELECT id, family_id, client_id, tenant_id, user_id, scopes, granted_at,
				refresh_expires_at, refresh_used_at, revoked_at
			FROM oauth_tokens WHERE refresh_hash = $1 FOR UPDATE`, refreshTokenHash).
			Scan(&id, &c.familyID, &c.clientID, &c.tenantID, &c.userID, &c.scopes, &c.grantedAt,
				&refreshExpires, &usedAt, &revoked)
		if errors.Is(err, pgx.ErrNoRows) {
			return errInvalidGrant("unknown refresh token")
		}
		if err != nil {
			return err
		}
		if c.clientID != clientID {
			return errInvalidGrant("refresh token was issued to another client")
		}
		if revoked != nil {
			return errInvalidGrant("refresh token revoked")
		}
		if usedAt != nil {
			// A rotated-out refresh token came back: it may have been stolen. Revoke the grant.
			if err := revokeFamily(ctx, tx, c.familyID); err != nil {
				return err
			}
			return errInvalidGrant("refresh token already used")
		}
		if s.now().After(refreshExpires) {
			return errInvalidGrant("refresh token expired")
		}
		if scope != "" {
			req, err := normalizeScopes(strings.Fields(scope))
			if err != nil {
				return &grantError{"invalid_scope", err.Error()}
			}
			for _, sc := range req {
				if !slices.Contains(c.scopes, sc) {
					return &grantError{"invalid_scope", "scope exceeds the grant"}
				}
			}
			c.scopes = req
		}
		if _, err := tx.Exec(ctx, "UPDATE oauth_tokens SET refresh_used_at = $2 WHERE id = $1", id, s.now()); err != nil {
			return err
		}
		resp, err = s.issue(ctx, tx, c)
		return err
	})
	return resp, err
}

// grant is what a token pair carries.
type grant struct {
	familyID  uuid.UUID
	clientID  string
	tenantID  uuid.UUID
	userID    uuid.UUID
	scopes    []string
	grantedAt time.Time
}

func (s *Server) issue(ctx context.Context, tx pgx.Tx, g grant) (*tokenResponse, error) {
	access, refresh := newToken(accessPrefix), newToken(refreshPrefix)
	now := s.now()
	_, err := tx.Exec(ctx, `INSERT INTO oauth_tokens (family_id, access_hash, refresh_hash, client_id, tenant_id,
			user_id, scopes, granted_at, created_at, expires_at, refresh_expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		g.familyID, hashToken(access), hashToken(refresh), g.clientID, g.tenantID, g.userID, g.scopes,
		g.grantedAt, now, now.Add(AccessTokenTTL), now.Add(RefreshTokenTTL))
	if err != nil {
		return nil, err
	}
	return &tokenResponse{
		AccessToken:  access,
		TokenType:    "Bearer",
		ExpiresIn:    int64(AccessTokenTTL / time.Second),
		RefreshToken: refresh,
		Scope:        strings.Join(g.scopes, " "),
	}, nil
}

func revokeFamily(ctx context.Context, tx pgx.Tx, family uuid.UUID) error {
	_, err := tx.Exec(ctx, "UPDATE oauth_tokens SET revoked_at = now() WHERE family_id = $1 AND revoked_at IS NULL", family)
	return err
}

// handleRevoke implements RFC 7009. Revoking an access or refresh token revokes its whole grant.
// The answer is 200 whether or not the token was known.
func (s *Server) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if cors(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid form body")
		return
	}
	token := r.PostForm.Get("token")
	if token == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "token is required")
		return
	}
	clientID := formClientID(r)
	h := hashToken(token)
	_, err := s.pool.Exec(r.Context(), `UPDATE oauth_tokens SET revoked_at = now()
		WHERE revoked_at IS NULL AND family_id IN (
			SELECT family_id FROM oauth_tokens
			WHERE (access_hash = $1 OR refresh_hash = $1) AND ($2 = '' OR client_id = $2))`, h, clientID)
	if err != nil {
		slog.Error("oauth: revoke", "err", err)
		writeError(w, http.StatusServiceUnavailable, "temporarily_unavailable", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}
