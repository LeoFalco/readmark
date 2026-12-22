// Package oauth is the OAuth 2.1 authorization server that MCP clients (Claude, Claude Code,
// Codex) use to get tokens for /mcp, following the MCP authorization spec:
//
//   - protected resource metadata (RFC 9728) and authorization server metadata (RFC 8414);
//   - dynamic client registration of public clients (RFC 7591);
//   - /authorize with PKCE S256 only and a consent screen that pre-selects read-only;
//   - /token for authorization_code and refresh_token (rotated, reuse revokes the family);
//   - /revoke (RFC 7009);
//   - a go-sdk TokenVerifier and middleware that also accept personal API tokens.
//
// Tokens are opaque random strings; the database keeps only their SHA-256.
package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/login"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// Scopes.
const (
	ScopeRead = "wa:read"
	ScopeSend = "wa:send"
)

// Lifetimes.
const (
	CodeTTL         = 60 * time.Second
	AccessTokenTTL  = time.Hour
	RefreshTokenTTL = 30 * 24 * time.Hour
)

// Token prefixes tell the kinds apart (and make leaked tokens easy to recognize).
const (
	accessPrefix  = "hub_at_"
	refreshPrefix = "hub_rt_"
	apiPrefix     = "hub_pat_"
	codePrefix    = "hub_ac_"
)

// TenantIDKey is the TokenInfo.Extra key holding the tenant id (a uuid string).
const TenantIDKey = "tenant_id"

var supportedScopes = []string{ScopeRead, ScopeSend}

// Sessions is the browser session of the consent screen; *login.Service implements it.
type Sessions interface {
	CurrentUser(r *http.Request) (login.User, bool)
	CSRFToken(u login.User) string
	CheckCSRF(r *http.Request, u login.User) bool
}

// Config configures the Server.
type Config struct {
	Pool *pgxpool.Pool
	// BaseURL is the public URL of the service, without a trailing slash. It is the issuer; the
	// protected resource is BaseURL + "/mcp".
	BaseURL  string
	Sessions Sessions
	// AllowRegister, when set, is asked before each dynamic client registration; returning false
	// answers 429. Hook for a rate limiter.
	AllowRegister func(r *http.Request) bool
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Server is the authorization server.
type Server struct {
	pool          *pgxpool.Pool
	baseURL       string
	resource      string
	sessions      Sessions
	allowRegister func(r *http.Request) bool
	now           func() time.Time
}

// New checks cfg and returns the Server.
func New(cfg Config) (*Server, error) {
	if cfg.Pool == nil || cfg.Sessions == nil {
		return nil, errors.New("oauth: pool and sessions are required")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, errors.New("oauth: invalid base URL")
	}
	base := strings.TrimSuffix(cfg.BaseURL, "/")
	s := &Server{
		pool:          cfg.Pool,
		baseURL:       base,
		resource:      base + "/mcp",
		sessions:      cfg.Sessions,
		allowRegister: cfg.AllowRegister,
		now:           cfg.Now,
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Resource returns the protected resource identifier, BaseURL + "/mcp".
func (s *Server) Resource() string { return s.resource }

// ResourceMetadataURL returns the URL of the protected resource metadata.
func (s *Server) ResourceMetadataURL() string {
	return s.baseURL + "/.well-known/oauth-protected-resource/mcp"
}

// Register adds the authorization server routes to mux.
func (s *Server) Register(mux *http.ServeMux) {
	prm := auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               s.resource,
		AuthorizationServers:   []string{s.baseURL},
		ScopesSupported:        supportedScopes,
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "Readmark WhatsApp MCP",
	})
	mux.Handle("/.well-known/oauth-protected-resource", prm)
	mux.Handle("/.well-known/oauth-protected-resource/mcp", prm)
	mux.HandleFunc("/.well-known/oauth-authorization-server", s.handleServerMetadata)
	mux.HandleFunc("/register", s.handleRegister)
	mux.HandleFunc("GET /authorize", s.handleAuthorize)
	mux.HandleFunc("POST /authorize", s.handleConsent)
	mux.HandleFunc("/token", s.handleToken)
	mux.HandleFunc("/revoke", s.handleRevoke)
}

// Middleware requires a valid bearer token (OAuth access token or personal API token). Without
// one it answers 401 with WWW-Authenticate: Bearer resource_metadata="...". The handler reads the
// token with auth.TokenInfoFromContext.
func (s *Server) Middleware(next http.Handler) http.Handler {
	return auth.RequireBearerToken(s.Verifier(), &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: s.ResourceMetadataURL(),
	})(next)
}

type serverMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	RevocationEndpoint                string   `json:"revocation_endpoint"`
	ScopesSupported                   []string `json:"scopes_supported"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	ResponseModesSupported            []string `json:"response_modes_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
	RevocationAuthMethodsSupported    []string `json:"revocation_endpoint_auth_methods_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
}

func (s *Server) handleServerMetadata(w http.ResponseWriter, r *http.Request) {
	if cors(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, serverMetadata{
		Issuer:                            s.baseURL,
		AuthorizationEndpoint:             s.baseURL + "/authorize",
		TokenEndpoint:                     s.baseURL + "/token",
		RegistrationEndpoint:              s.baseURL + "/register",
		RevocationEndpoint:                s.baseURL + "/revoke",
		ScopesSupported:                   supportedScopes,
		ResponseTypesSupported:            []string{"code"},
		ResponseModesSupported:            []string{"query"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported: []string{"none"},
		RevocationAuthMethodsSupported:    []string{"none"},
		CodeChallengeMethodsSupported:     []string{"S256"},
	})
}

// cors sets the CORS headers of the endpoints browser-based clients call (no cookies are used on
// them) and answers preflight requests. It reports whether the request was a preflight.
func cors(w http.ResponseWriter, r *http.Request) bool {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, MCP-Protocol-Version")
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// oauthError is an RFC 6749 error response.
type oauthError struct {
	Error       string `json:"error"`
	Description string `json:"error_description,omitempty"`
}

func writeError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, oauthError{Error: code, Description: desc})
}

func hashToken(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

func newToken(prefix string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("oauth: random: %v", err))
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// normalizeScopes returns the known scopes of list, in canonical order, with wa:read always
// included when wa:send is (sending implies reading). Unknown scopes are an error.
func normalizeScopes(list []string) ([]string, error) {
	var read, send bool
	for _, sc := range list {
		switch sc {
		case ScopeRead:
			read = true
		case ScopeSend:
			send = true
		case "":
		default:
			return nil, fmt.Errorf("unknown scope %q", sc)
		}
	}
	var out []string
	if read || send {
		out = append(out, ScopeRead)
	}
	if send {
		out = append(out, ScopeSend)
	}
	return out, nil
}
