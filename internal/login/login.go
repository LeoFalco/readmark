// Package login signs users in with GitHub or Google and keeps their browser session.
//
// The upstream login uses state and PKCE; both live in a short-lived signed cookie. A successful
// login creates, on first sight of the account, a tenant, a users row and an identities row, then
// a server-side web session whose token travels in a signed cookie (HttpOnly, SameSite=Lax, Secure
// on https). Login looks accounts up in identities, which has no row level security, and writes
// users inside db.WithTenant, so it works whether or not users has row level security.
package login

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"
)

const (
	sessionCookie = "hub_session"
	flowCookie    = "hub_login"
	// SessionTTL is how long a browser session lasts.
	SessionTTL = 30 * 24 * time.Hour
	flowTTL    = 10 * time.Minute
)

// ErrTenantLimit is returned when a new account would exceed Config.MaxTenants.
var ErrTenantLimit = errors.New("login: tenant limit reached")

// User is a signed-in user.
type User struct {
	ID       uuid.UUID
	TenantID uuid.UUID
	Provider string
	Email    string
	// Name and AvatarURL come from the provider at the last login; either may be empty.
	Name      string
	AvatarURL string
	// session is the hash of the web session token, for the CSRF token.
	session []byte
}

// Config configures the Service.
type Config struct {
	Pool *pgxpool.Pool
	// BaseURL is the public URL of the service, without a trailing slash.
	BaseURL string
	// SessionKey signs cookies and CSRF tokens; at least 32 bytes.
	SessionKey []byte
	Providers  []Provider
	// MaxTenants caps the number of accounts; 0 means no cap.
	MaxTenants int
	// HTTPClient is used for the upstream token exchange and user info; nil means the default.
	HTTPClient *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Service holds the login handlers and reads the session of a request.
type Service struct {
	pool       *pgxpool.Pool
	baseURL    string
	secure     bool
	signer     signer
	csrfKey    []byte
	providers  map[string]Provider
	names      []string
	maxTenants int
	httpClient *http.Client
	now        func() time.Time
}

// New checks cfg and returns the Service.
func New(cfg Config) (*Service, error) {
	if cfg.Pool == nil {
		return nil, errors.New("login: no database pool")
	}
	if len(cfg.SessionKey) < 32 {
		return nil, errors.New("login: session key shorter than 32 bytes")
	}
	base, err := url.Parse(cfg.BaseURL)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return nil, errors.New("login: invalid base URL")
	}
	s := &Service{
		pool:       cfg.Pool,
		baseURL:    strings.TrimSuffix(cfg.BaseURL, "/"),
		secure:     base.Scheme == "https",
		signer:     newSigner(cfg.SessionKey, "cookie"),
		csrfKey:    newSigner(cfg.SessionKey, "csrf").key,
		providers:  map[string]Provider{},
		maxTenants: cfg.MaxTenants,
		httpClient: cfg.HTTPClient,
		now:        cfg.Now,
	}
	if s.now == nil {
		s.now = time.Now
	}
	for _, p := range cfg.Providers {
		if p.Name == "" || p.FetchIdentity == nil {
			return nil, errors.New("login: provider without name or FetchIdentity")
		}
		if p.OAuth2.RedirectURL == "" {
			p.OAuth2.RedirectURL = s.baseURL + "/auth/callback/" + p.Name
		}
		s.providers[p.Name] = p
		s.names = append(s.names, p.Name)
	}
	sort.Strings(s.names)
	return s, nil
}

// Register adds the login routes to mux.
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("GET /login/{provider}", s.handleStart)
	mux.HandleFunc("GET /auth/callback/{provider}", s.handleCallback)
	mux.HandleFunc("POST /logout", s.handleLogout)
}

// LoginURL returns the login page URL that comes back to returnTo (a local path) after login.
func LoginURL(returnTo string) string {
	return "/login?return=" + url.QueryEscape(returnTo)
}

// safeReturn keeps only local paths, so the return parameter cannot send the user to another site.
func safeReturn(p string) string {
	// Browsers drop tabs and newlines inside URLs and read a backslash as a slash, so "/\t/evil"
	// would become "//evil": refuse every control character and backslash outright.
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") ||
		strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
		return "/"
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") ||
		strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	return p
}

var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Sign in - Readmark</title><style>body{font-family:system-ui,sans-serif;margin:0;padding:4rem 1rem;background:#0b1f24;color:#eaf4f2;line-height:1.6}main{max-width:26rem;margin:0 auto;padding:2rem;background:#102b31;border:1px solid #1d3b42;border-radius:16px}.brand{display:flex;align-items:center;gap:.5rem;margin:0 0 1.5rem;font-weight:500;font-size:1.125rem}.brand svg{color:#5fe3be}h1{margin:0 0 1rem;font-size:1.5rem;font-weight:400}p{margin:0 0 1rem}code{font-size:.875em;word-break:break-all}ul{list-style:none;margin:0;padding:0}a{color:#5fe3be}a.btn,button{display:block;width:100%;box-sizing:border-box;margin:.75rem 0 0;padding:.65rem 1rem;border:0;border-radius:10px;background:#5fe3be;color:#06302a;font:inherit;font-weight:500;text-align:center;text-decoration:none;cursor:pointer}li+li a.btn,button[value=deny]{background:none;color:#eaf4f2;box-shadow:inset 0 0 0 1px #5a8a90}[role=alert]{padding:.75rem 1rem;border-radius:10px;background:#3a1e1e;color:#ff8a7a}</style></head>
<body><main>
<p class="brand"><svg width="29" height="18" viewBox="0 0 52 32" aria-hidden="true"><path d="M3 17 L12 27 L49 4" fill="none" stroke="currentColor" stroke-width="3.6" stroke-linecap="round" stroke-linejoin="round"/></svg>readmark</p>
<h1>Sign in</h1>
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
<ul>
{{range .Providers}}<li><a class="btn" href="{{.URL}}">Continue with {{.Label}}</a></li>{{end}}
</ul>
</main></body></html>`))

type providerLink struct {
	Label string
	URL   string
}

func (s *Service) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	ret := safeReturn(r.URL.Query().Get("return"))
	var links []providerLink
	for _, name := range s.names {
		links = append(links, providerLink{
			Label: s.providers[name].Label,
			URL:   "/login/" + name + "?return=" + url.QueryEscape(ret),
		})
	}
	s.renderLogin(w, http.StatusOK, links, "")
}

func (s *Service) renderLogin(w http.ResponseWriter, status int, links []providerLink, msg string) {
	setPageHeaders(w)
	w.WriteHeader(status)
	loginPage.Execute(w, struct {
		Providers []providerLink
		Error     string
	}{links, msg})
}

func setPageHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
}

// flow is the state of an upstream login in progress, kept in a signed cookie.
type flow struct {
	Provider string    `json:"p"`
	State    string    `json:"s"`
	Verifier string    `json:"v"`
	Return   string    `json:"r"`
	Expires  time.Time `json:"e"`
}

func (s *Service) handleStart(w http.ResponseWriter, r *http.Request) {
	p, ok := s.providers[r.PathValue("provider")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	f := flow{
		Provider: p.Name,
		State:    randomString(24),
		Verifier: oauth2.GenerateVerifier(),
		Return:   safeReturn(r.URL.Query().Get("return")),
		Expires:  s.now().Add(flowTTL),
	}
	if err := s.setCookie(w, flowCookie, f, flowTTL); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, p.OAuth2.AuthCodeURL(f.State, oauth2.S256ChallengeOption(f.Verifier)), http.StatusFound)
}

func (s *Service) handleCallback(w http.ResponseWriter, r *http.Request) {
	p, ok := s.providers[r.PathValue("provider")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	var f flow
	err := s.readCookie(r, flowCookie, &f)
	s.clearCookie(w, flowCookie)
	q := r.URL.Query()
	if err != nil || f.Provider != p.Name || s.now().After(f.Expires) || q.Get("state") == "" ||
		!hmac.Equal([]byte(q.Get("state")), []byte(f.State)) {
		s.renderLogin(w, http.StatusBadRequest, nil, "The sign-in attempt expired or is invalid. Please try again.")
		return
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		s.renderLogin(w, http.StatusBadRequest, nil, "Sign-in was cancelled.")
		return
	}

	ctx := r.Context()
	if s.httpClient != nil {
		ctx = context.WithValue(ctx, oauth2.HTTPClient, s.httpClient)
	}
	tok, err := p.OAuth2.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		slog.Warn("login: code exchange failed", "provider", p.Name, "err", err)
		s.renderLogin(w, http.StatusBadGateway, nil, "Sign-in failed. Please try again.")
		return
	}
	id, err := p.FetchIdentity(ctx, p.OAuth2.Client(ctx, tok))
	if err != nil {
		slog.Warn("login: fetch identity failed", "provider", p.Name, "err", err)
		s.renderLogin(w, http.StatusBadGateway, nil, "Sign-in failed. Please try again.")
		return
	}

	u, err := s.findOrCreate(r.Context(), p.Name, id)
	if errors.Is(err, ErrTenantLimit) {
		s.renderLogin(w, http.StatusForbidden, nil, "The service is not accepting new accounts right now.")
		return
	}
	if err != nil {
		slog.Error("login: find or create user", "provider", p.Name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if err := s.startSession(r.Context(), w, u); err != nil {
		slog.Error("login: start session", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, f.Return, http.StatusFound)
}

// findOrCreate returns the user of the identity, creating the tenant and user on first login.
func (s *Service) findOrCreate(ctx context.Context, provider string, id Identity) (User, error) {
	for attempt := 0; attempt < 2; attempt++ {
		u := User{Provider: provider}
		err := s.pool.QueryRow(ctx, `
			UPDATE identities SET email = COALESCE($3, email), name = COALESCE($4, name), avatar_url = COALESCE($5, avatar_url)
			WHERE provider = $1 AND provider_user_id = $2
			RETURNING user_id, tenant_id, COALESCE(email, ''), COALESCE(name, ''), COALESCE(avatar_url, '')`,
			provider, id.ProviderUserID, nullIfEmpty(id.Email), nullIfEmpty(id.Name), nullIfEmpty(id.AvatarURL)).
			Scan(&u.ID, &u.TenantID, &u.Email, &u.Name, &u.AvatarURL)
		if err == nil {
			return u, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return User{}, err
		}

		u.ID, u.TenantID, u.Email, u.Name, u.AvatarURL = uuid.New(), uuid.New(), id.Email, id.Name, id.AvatarURL
		// WithTenant sets app.tenant_id to the new tenant, so the inserts pass row level security
		// if tenants or users have it.
		err = db.WithTenant(ctx, s.pool, u.TenantID, func(tx pgx.Tx) error {
			if s.maxTenants > 0 {
				// The lock serializes first logins, so two cannot both take the last account.
				if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('hub_login_accounts'))"); err != nil {
					return err
				}
				var n int
				if err := tx.QueryRow(ctx, "SELECT count(DISTINCT tenant_id) FROM identities").Scan(&n); err != nil {
					return err
				}
				if n >= s.maxTenants {
					return ErrTenantLimit
				}
			}
			if _, err := tx.Exec(ctx, "INSERT INTO tenants (id) VALUES ($1)", u.TenantID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO users (id, tenant_id, provider, provider_user_id, email)
				VALUES ($1, $2, $3, $4, $5)`, u.ID, u.TenantID, provider, id.ProviderUserID, nullIfEmpty(id.Email)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO identities (provider, provider_user_id, user_id, tenant_id, email, name, avatar_url)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`, provider, id.ProviderUserID, u.ID, u.TenantID, nullIfEmpty(id.Email),
				nullIfEmpty(id.Name), nullIfEmpty(id.AvatarURL))
			return err
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			continue // a concurrent first login created it; read it
		}
		if err != nil {
			return User{}, err
		}
		return u, nil
	}
	return User{}, errors.New("login: identity keeps conflicting")
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

type sessionValue struct {
	Token string `json:"t"`
}

func (s *Service) startSession(ctx context.Context, w http.ResponseWriter, u User) error {
	token := randomString(32)
	if _, err := s.pool.Exec(ctx, `INSERT INTO web_sessions (hash, user_id, tenant_id, expires_at)
		VALUES ($1, $2, $3, $4)`, hashToken(token), u.ID, u.TenantID, s.now().Add(SessionTTL)); err != nil {
		return err
	}
	return s.setCookie(w, sessionCookie, sessionValue{Token: token}, SessionTTL)
}

// CurrentUser returns the user signed in on r, if any. The session must exist, be unexpired and
// not revoked.
func (s *Service) CurrentUser(r *http.Request) (User, bool) {
	var v sessionValue
	if err := s.readCookie(r, sessionCookie, &v); err != nil || v.Token == "" {
		return User{}, false
	}
	h := hashToken(v.Token)
	u := User{session: h}
	err := s.pool.QueryRow(r.Context(), `
		SELECT i.user_id, i.tenant_id, i.provider, COALESCE(i.email, ''), COALESCE(i.name, ''), COALESCE(i.avatar_url, '')
		FROM web_sessions ws JOIN identities i ON i.user_id = ws.user_id
		WHERE ws.hash = $1 AND ws.revoked_at IS NULL AND ws.expires_at > $2`,
		h, s.now()).Scan(&u.ID, &u.TenantID, &u.Provider, &u.Email, &u.Name, &u.AvatarURL)
	if err != nil {
		return User{}, false
	}
	return u, true
}

// CSRFToken returns the token that forms posted by u's session must carry.
func (s *Service) CSRFToken(u User) string {
	m := hmac.New(sha256.New, s.csrfKey)
	m.Write(u.session)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// CheckCSRF reports whether r, a form post of u's session, carries u's CSRF token in the "csrf"
// field and, when the browser sent an Origin, comes from the service's own origin.
func (s *Service) CheckCSRF(r *http.Request, u User) bool {
	if o := r.Header.Get("Origin"); o != "" && o != s.origin() {
		return false
	}
	got := r.PostFormValue("csrf")
	return got != "" && hmac.Equal([]byte(got), []byte(s.CSRFToken(u)))
}

func (s *Service) origin() string {
	u, _ := url.Parse(s.baseURL)
	return u.Scheme + "://" + u.Host
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) {
	u, ok := s.CurrentUser(r)
	if ok {
		if !s.CheckCSRF(r, u) {
			http.Error(w, "invalid form, reload the page", http.StatusForbidden)
			return
		}
		if _, err := s.pool.Exec(r.Context(), "UPDATE web_sessions SET revoked_at = now() WHERE hash = $1", u.session); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	s.clearCookie(w, sessionCookie)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func hashToken(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("login: random: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b)
}
