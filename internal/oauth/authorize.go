package oauth

import (
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/LeoFalco/hub/internal/login"
	"github.com/jackc/pgx/v5"
)

// authRequest is a validated authorization request.
type authRequest struct {
	ClientID      string
	ClientName    string
	RedirectURI   string
	State         string
	CodeChallenge string
	Scope         string // as requested, passed through the consent form
	Resource      string
}

// redirectError is an error to report to the client through its redirect URI.
type redirectError struct {
	code, desc string
}

var codeChallengeRE = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// parseAuthRequest validates the parameters of an authorization request. A bad client or
// redirect_uri is returned as a plain error (shown to the user, never redirected); other problems
// are a *redirectError with the request parsed so far.
func (s *Server) parseAuthRequest(r *http.Request, form url.Values) (*authRequest, error) {
	ar := &authRequest{
		ClientID:    form.Get("client_id"),
		RedirectURI: form.Get("redirect_uri"),
		State:       form.Get("state"),
	}
	if ar.ClientID == "" {
		return nil, userError("The request has no client_id.")
	}
	var registered []string
	err := s.pool.QueryRow(r.Context(), "SELECT name, redirect_uris FROM oauth_clients WHERE client_id = $1",
		ar.ClientID).Scan(&ar.ClientName, &registered)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, userError("This application is not registered. Reconnect it from the application.")
	}
	if err != nil {
		return nil, err
	}
	if ar.RedirectURI == "" || !matchRedirectURI(registered, ar.RedirectURI) {
		return nil, userError("The redirect address of this request is not registered for the application.")
	}

	if form.Get("response_type") != "code" {
		return ar, &redirectError{"unsupported_response_type", "response_type must be code"}
	}
	ar.CodeChallenge = form.Get("code_challenge")
	if form.Get("code_challenge_method") != "S256" || !codeChallengeRE.MatchString(ar.CodeChallenge) {
		return ar, &redirectError{"invalid_request", "PKCE with code_challenge_method S256 is required"}
	}
	ar.Resource = form.Get("resource")
	if ar.Resource != "" && ar.Resource != s.resource {
		return ar, &redirectError{"invalid_target", "unknown resource"}
	}
	ar.Scope = form.Get("scope")
	if _, err := normalizeScopes(strings.Fields(ar.Scope)); err != nil {
		return ar, &redirectError{"invalid_scope", err.Error()}
	}
	return ar, nil
}

func (e *redirectError) Error() string { return e.code }

// MayAskSend reports whether the consent screen offers wa:send: when the client asked for it or
// named no scope.
func (ar *authRequest) MayAskSend() bool {
	return ar.Scope == "" || slices.Contains(strings.Fields(ar.Scope), ScopeSend)
}

// userError is a problem with the client or redirect_uri, shown to the user instead of redirected.
type userError string

func (e userError) Error() string { return string(e) }

// redirect sends the user back to the client with params, the state and the issuer (RFC 9207).
func (s *Server) redirect(w http.ResponseWriter, r *http.Request, ar *authRequest, params url.Values) {
	u, _ := url.Parse(ar.RedirectURI)
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	if ar.State != "" {
		q.Set("state", ar.State)
	}
	q.Set("iss", s.baseURL)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// handleAuthRequestError answers a failed parseAuthRequest and reports whether there was one.
func (s *Server) handleAuthRequestError(w http.ResponseWriter, r *http.Request, ar *authRequest, err error) bool {
	if err == nil {
		return false
	}
	var re *redirectError
	if errors.As(err, &re) {
		s.redirect(w, r, ar, url.Values{"error": {re.code}, "error_description": {re.desc}})
		return true
	}
	var ue userError
	if errors.As(err, &ue) {
		renderError(w, http.StatusBadRequest, string(ue))
		return true
	}
	slog.Error("oauth: authorize", "err", err)
	renderError(w, http.StatusInternalServerError, "Something went wrong. Please try again.")
	return true
}

func (s *Server) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	ar, err := s.parseAuthRequest(r, r.URL.Query())
	if s.handleAuthRequestError(w, r, ar, err) {
		return
	}
	u, ok := s.sessions.CurrentUser(r)
	if !ok {
		http.Redirect(w, r, login.LoginURL(r.URL.RequestURI()), http.StatusFound)
		return
	}
	setPageHeaders(w, ar.RedirectURI)
	w.WriteHeader(http.StatusOK)
	consentPage.Execute(w, consentData{
		Req:   ar,
		Email: u.Email,
		CSRF:  s.sessions.CSRFToken(u),
		Host:  redirectHost(ar.RedirectURI),
	})
}

func (s *Server) handleConsent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		renderError(w, http.StatusBadRequest, "Invalid form.")
		return
	}
	ar, err := s.parseAuthRequest(r, r.PostForm)
	if s.handleAuthRequestError(w, r, ar, err) {
		return
	}
	u, ok := s.sessions.CurrentUser(r)
	if !ok {
		renderError(w, http.StatusForbidden, "Your session expired. Start the connection again from the application.")
		return
	}
	if !s.sessions.CheckCSRF(r, u) {
		renderError(w, http.StatusForbidden, "Invalid form. Start the connection again from the application.")
		return
	}
	if r.PostForm.Get("action") != "allow" {
		s.redirect(w, r, ar, url.Values{"error": {"access_denied"}, "error_description": {"the user denied access"}})
		return
	}
	scopes := []string{ScopeRead}
	if r.PostForm.Get("send") == "on" && ar.MayAskSend() {
		scopes = append(scopes, ScopeSend)
	}

	code := newToken(codePrefix)
	_, err = s.pool.Exec(r.Context(), `INSERT INTO oauth_codes
		(hash, client_id, tenant_id, user_id, redirect_uri, code_challenge, scopes, resource, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		hashToken(code), ar.ClientID, u.TenantID, u.ID, ar.RedirectURI, ar.CodeChallenge, scopes,
		nullIfEmpty(ar.Resource), s.now().Add(CodeTTL))
	if err != nil {
		slog.Error("oauth: store code", "err", err)
		renderError(w, http.StatusInternalServerError, "Something went wrong. Please try again.")
		return
	}
	s.redirect(w, r, ar, url.Values{"code": {code}})
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func redirectHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// setPageHeaders sets the headers of the HTML pages: no caching, no framing (clickjacking), and a
// CSP whose form-action allows the redirect to the client after the consent form.
func setPageHeaders(w http.ResponseWriter, redirectURI string) {
	formAction := "'self'"
	if u, err := url.Parse(redirectURI); err == nil && u.Host != "" {
		formAction += " " + u.Scheme + "://" + u.Host
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action "+formAction+"; frame-ancestors 'none'")
	h.Set("Referrer-Policy", "no-referrer")
}

func renderError(w http.ResponseWriter, status int, msg string) {
	setPageHeaders(w, "")
	w.WriteHeader(status)
	errorPage.Execute(w, msg)
}

type consentData struct {
	Req   *authRequest
	Email string
	CSRF  string
	Host  string
}

const pageHead = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Readmark</title><style>body{font-family:system-ui,sans-serif;margin:0;padding:4rem 1rem;background:#0b1f24;color:#eaf4f2;line-height:1.6}main{max-width:26rem;margin:0 auto;padding:2rem;background:#102b31;border:1px solid #1d3b42;border-radius:16px}.brand{display:flex;align-items:center;gap:.5rem;margin:0 0 1.5rem;font-weight:500;font-size:1.125rem}.brand svg{color:#5fe3be}h1{margin:0 0 1rem;font-size:1.5rem;font-weight:400}p{margin:0 0 1rem}code{font-size:.875em;word-break:break-all}ul{list-style:none;margin:0;padding:0}a{color:#5fe3be}a.btn,button{display:block;width:100%;box-sizing:border-box;margin:.75rem 0 0;padding:.65rem 1rem;border:0;border-radius:10px;background:#5fe3be;color:#06302a;font:inherit;font-weight:500;text-align:center;text-decoration:none;cursor:pointer}li+li a.btn,button[value=deny]{background:none;color:#eaf4f2;box-shadow:inset 0 0 0 1px #5a8a90}[role=alert]{padding:.75rem 1rem;border-radius:10px;background:#3a1e1e;color:#ff8a7a}</style></head>
<body><main>
<p class="brand"><svg width="29" height="18" viewBox="0 0 52 32" aria-hidden="true"><path d="M3 17 L12 27 L49 4" fill="none" stroke="currentColor" stroke-width="3.6" stroke-linecap="round" stroke-linejoin="round"/></svg>readmark</p>`

var consentPage = template.Must(template.New("consent").Parse(pageHead + `
<h1>Connect {{.Req.ClientName}}</h1>
<p><strong>{{.Req.ClientName}}</strong> wants to access your WhatsApp through Readmark{{if .Email}} as {{.Email}}{{end}}.
After you allow it, you will return to <code>{{.Host}}</code>.</p>
<form method="post" action="/authorize">
<input type="hidden" name="csrf" value="{{.CSRF}}">
<input type="hidden" name="client_id" value="{{.Req.ClientID}}">
<input type="hidden" name="redirect_uri" value="{{.Req.RedirectURI}}">
<input type="hidden" name="response_type" value="code">
<input type="hidden" name="code_challenge" value="{{.Req.CodeChallenge}}">
<input type="hidden" name="code_challenge_method" value="S256">
<input type="hidden" name="state" value="{{.Req.State}}">
<input type="hidden" name="scope" value="{{.Req.Scope}}">
<input type="hidden" name="resource" value="{{.Req.Resource}}">
<p>It will be able to read your chats, messages and contacts.</p>
{{if .Req.MayAskSend}}<p><label><input type="checkbox" name="send"> Also allow sending messages and changing chats</label></p>{{end}}
<p><button type="submit" name="action" value="allow">Allow</button>
<button type="submit" name="action" value="deny">Deny</button></p>
</form>
</main></body></html>`))

var errorPage = template.Must(template.New("error").Parse(pageHead + `
<h1>Cannot connect</h1>
<p>{{.}}</p>
</main></body></html>`))
