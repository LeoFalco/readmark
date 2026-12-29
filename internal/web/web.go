// Package web is the server-rendered panel: the landing page, the dashboard (session status,
// pairing with a phone code, unpairing), the connected OAuth apps, the personal API tokens, the
// MCP connection instructions and account deletion. Pages use html/template and a small embedded
// script for the status polling. Only the Sentry browser SDK loads from another origin, and only
// when a DSN is configured. Every state-changing form carries the
// login CSRF token.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/LeoFalco/readmark/internal/login"
	"github.com/LeoFalco/readmark/internal/oauth"
	"github.com/LeoFalco/readmark/internal/sessions"
	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"rsc.io/qr"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

type Config struct {
	BaseURL  string
	Login    *login.Service
	Sessions *sessions.Manager
	OAuth    *oauth.Server
	// Providers are the login options of the landing page.
	Providers []login.Provider
	// Retention is how long messages are kept, for the landing page.
	Retention time.Duration
	Log       *slog.Logger
	// SentryDSN turns on Sentry in the browser (errors, traces, session replay); Release is the
	// version it reports. Empty DSN: the pages load nothing from Sentry.
	SentryDSN string
	Release   string
}

type Panel struct {
	cfg   Config
	pages map[string]*template.Template
	csp   string
}

// sentryCDN serves the browser SDK that layout.html loads, pinned there by version and hash.
const sentryCDN = "https://browser.sentry-cdn.com"

var pageNames = []string{"landing", "dashboard", "tokens", "connect", "account"}

func New(cfg Config) (*Panel, error) {
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	p := &Panel{cfg: cfg, pages: map[string]*template.Template{}}
	imgSrc := "'self'"
	for _, pr := range cfg.Providers {
		if pr.AvatarHost != "" {
			imgSrc += " " + pr.AvatarHost
		}
	}
	scriptSrc, connectSrc := "'self'", "'self'"
	if cfg.SentryDSN != "" {
		dsn, err := url.Parse(cfg.SentryDSN)
		if err != nil || dsn.Host == "" {
			return nil, errors.New("web: the Sentry DSN is not a URL")
		}
		scriptSrc += " " + sentryCDN
		connectSrc += " https://" + dsn.Host
	}
	p.csp = "default-src 'none'; script-src " + scriptSrc + "; style-src 'self'; font-src 'self'; img-src " + imgSrc +
		"; connect-src " + connectSrc + "; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
	versions, err := assetVersions()
	if err != nil {
		return nil, err
	}
	funcs := template.FuncMap{
		"time": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
		"join": strings.Join,
		// asset is the URL of a static file. It changes with the file's content, so browsers that
		// cached the old one (staticHandler lets them, for an hour) fetch the new one.
		"asset": func(name string) string { return "/static/" + name + "?v=" + versions[name] },
		// initials stands in for a missing profile photo: the first letters of the first and last word.
		"initials": func(s string) string {
			w := strings.Fields(strings.SplitN(s, "@", 2)[0])
			if len(w) == 0 {
				return "?"
			}
			out := []rune(w[0])[:1]
			if len(w) > 1 {
				out = append(out, []rune(w[len(w)-1])[0])
			}
			return strings.ToUpper(string(out))
		},
	}
	for _, name := range pageNames {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(templateFiles, "templates/layout.html", "templates/status.html", "templates/"+name+".html")
		if err != nil {
			return nil, err
		}
		p.pages[name] = t
	}
	return p, nil
}

func assetVersions() (map[string]string, error) {
	out := map[string]string{}
	err := fs.WalkDir(staticFiles, "static", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := staticFiles.ReadFile(path)
		sum := sha256.Sum256(data)
		out[strings.TrimPrefix(path, "static/")] = hex.EncodeToString(sum[:4])
		return err
	})
	return out, err
}

func (p *Panel) Register(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFiles, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler(http.FileServerFS(static))))
	mux.HandleFunc("GET /{$}", p.landing)
	mux.HandleFunc("GET /dashboard", p.user(p.dashboard))
	mux.HandleFunc("GET /dashboard/status", p.user(p.statusFragment))
	mux.HandleFunc("POST /dashboard/pair", p.form(p.pair))
	mux.HandleFunc("POST /dashboard/pair-qr", p.form(p.pairQR))
	mux.HandleFunc("POST /dashboard/unpair", p.form(p.unpair))
	mux.HandleFunc("GET /apps", p.user(p.apps))
	mux.HandleFunc("POST /apps/{id}/revoke", p.form(p.revokeApp))
	mux.HandleFunc("GET /tokens", p.user(p.tokens))
	mux.HandleFunc("POST /tokens", p.form(p.createToken))
	mux.HandleFunc("POST /tokens/{id}/revoke", p.form(p.revokeToken))
	mux.HandleFunc("GET /connect", p.user(p.connect))
	mux.HandleFunc("GET /account", p.user(p.account))
	mux.HandleFunc("POST /account/delete", p.form(p.deleteAccount))
}

func staticHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

type userHandler func(w http.ResponseWriter, r *http.Request, u login.User)

// currentUser is the signed-in user, whom it also names on what Sentry records for the request.
func (p *Panel) currentUser(r *http.Request) (login.User, bool) {
	u, ok := p.cfg.Login.CurrentUser(r)
	if hub := sentry.GetHubFromContext(r.Context()); ok && hub != nil {
		hub.Scope().SetUser(sentry.User{ID: u.TenantID.String(), Email: u.Email, Name: u.Name})
	}
	return u, ok
}

func (p *Panel) user(h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := p.currentUser(r)
		if !ok {
			if r.Header.Get("HX-Request") != "" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, login.LoginURL(r.URL.Path), http.StatusFound)
			return
		}
		h(w, r, u)
	}
}

func (p *Panel) form(h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		u, ok := p.currentUser(r)
		if !ok {
			http.Error(w, "your session expired; sign in again", http.StatusForbidden)
			return
		}
		if !p.cfg.Login.CheckCSRF(r, u) {
			http.Error(w, "invalid form; reload the page and try again", http.StatusForbidden)
			return
		}
		h(w, r, u)
	}
}

type page struct {
	Title string
	// Active is the name of the page, which the navigation marks as current.
	Active  string
	User    *login.User
	CSRF    string
	BaseURL string
	Error   string
	Data    any
	// SentryDSN and Release configure Sentry in the browser; empty DSN leaves it out.
	SentryDSN string
	Release   string
}

func (p *Panel) render(w http.ResponseWriter, name string, status int, pg page) {
	pg.Active = name
	p.execute(w, name, "layout.html", status, pg)
}

func (p *Panel) execute(w http.ResponseWriter, name, tmpl string, status int, pg page) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy", p.csp)
	pg.BaseURL, pg.SentryDSN, pg.Release = p.cfg.BaseURL, p.cfg.SentryDSN, p.cfg.Release
	w.WriteHeader(status)
	if err := p.pages[name].ExecuteTemplate(w, tmpl, pg); err != nil {
		p.cfg.Log.Error("web: render", "page", name, "err", err)
	}
}

func (p *Panel) userPage(u login.User, title string, data any) page {
	return page{Title: title, User: &u, CSRF: p.cfg.Login.CSRFToken(u), Data: data}
}

func (p *Panel) fail(w http.ResponseWriter, what string, err error) {
	p.cfg.Log.Error("web: "+what, "err", err)
	http.Error(w, "something went wrong; please try again", http.StatusInternalServerError)
}

// --- landing

type landingData struct {
	Providers  []login.Provider
	SlotsFull  bool
	SignupFull bool
	Retention  string
}

func (p *Panel) landing(w http.ResponseWriter, r *http.Request) {
	if _, ok := p.cfg.Login.CurrentUser(r); ok {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	d := landingData{Providers: p.cfg.Providers, Retention: days(p.cfg.Retention)}
	var err error
	if d.SlotsFull, err = p.cfg.Sessions.Full(r.Context()); err == nil {
		d.SignupFull, err = p.cfg.Login.AccountsFull(r.Context())
	}
	if err != nil {
		p.cfg.Log.Error("web: capacity", "err", err)
	}
	p.render(w, "landing", http.StatusOK, page{Data: d})
}

func days(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d == day:
		return "1 day"
	case d%day == 0:
		return fmt.Sprintf("%d days", d/day)
	}
	return fmt.Sprintf("%d hours", int(d.Hours()+0.5))
}

// --- dashboard

type dashboardData struct {
	Status Status
	Code   string
	Phone  string
}

type Status struct {
	State   sessions.Status
	Label   string
	Help    string
	Paired  bool // a device is linked or linking: offer unpairing
	CanPair bool
	// QR is the code to scan, as an SVG, while a pairing by QR waits for the phone.
	QR       template.HTML
	Phone    string
	PairedAt *time.Time
}

func (p *Panel) status(ctx context.Context, tenant uuid.UUID) (Status, error) {
	st, err := p.cfg.Sessions.State(ctx, tenant)
	if err != nil {
		return Status{}, err
	}
	s := Status{State: st.Status, PairedAt: st.PairedAt}
	if len(st.Phone) > 4 {
		s.Phone = "+" + strings.Repeat("*", len(st.Phone)-4) + st.Phone[len(st.Phone)-4:]
	}
	switch s.State {
	case sessions.StatusConnected:
		s.Label, s.Help = "Connected", "Your number is linked and Readmark is receiving messages."
	case sessions.StatusDisconnected:
		s.Label, s.Help = "Disconnected", "The link exists but the connection dropped; Readmark keeps retrying."
	case sessions.StatusPairing:
		if code := p.cfg.Sessions.QR(tenant); code != "" {
			s.QR = qrSVG(code)
			s.Label, s.Help = "Waiting for the scan", "Scan the QR code with your phone. It refreshes on its own."
		} else {
			s.Label, s.Help = "Waiting for the code", "Type the pairing code on your phone. It expires after a few minutes."
		}
	case sessions.StatusLoggedOut:
		s.Label, s.Help = "Logged out", "The device was unlinked on your phone. Pair again to reconnect."
	default:
		s.Label, s.Help = "Not paired", "No WhatsApp number is linked yet. Pair one to start."
	}
	s.Paired = st.Linked || s.State == sessions.StatusPairing
	s.CanPair = !st.Linked
	return s, nil
}

// qrSVG draws text as a QR code: black on white whatever the theme, or phones fail to read it.
func qrSVG(text string) template.HTML {
	c, err := qr.Encode(text, qr.L)
	if err != nil {
		return ""
	}
	const quiet = 4
	n := c.Size + 2*quiet
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="qr" viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img" aria-label="QR code to link WhatsApp"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n, n, n)
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+quiet, y+quiet)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return template.HTML(b.String())
}

func (p *Panel) dashboard(w http.ResponseWriter, r *http.Request, u login.User) {
	p.renderDashboard(w, r, u, "", "", "")
}

func (p *Panel) renderDashboard(w http.ResponseWriter, r *http.Request, u login.User, code, phone, errMsg string) {
	st, err := p.status(r.Context(), u.TenantID)
	if err != nil {
		p.fail(w, "status", err)
		return
	}
	pg := p.userPage(u, "Dashboard", dashboardData{Status: st, Code: code, Phone: phone})
	pg.Error = errMsg
	p.render(w, "dashboard", http.StatusOK, pg)
}

func (p *Panel) statusFragment(w http.ResponseWriter, r *http.Request, u login.User) {
	st, err := p.status(r.Context(), u.TenantID)
	if err != nil {
		p.fail(w, "status", err)
		return
	}
	p.execute(w, "dashboard", "status", http.StatusOK, page{Data: dashboardData{Status: st}})
}

func (p *Panel) pair(w http.ResponseWriter, r *http.Request, u login.User) {
	phone := r.PostFormValue("phone")
	code, err := p.cfg.Sessions.Pair(r.Context(), u.TenantID, phone)
	if err != nil {
		p.pairFailed(w, r, u, phone, err)
		return
	}
	p.renderDashboard(w, r, u, code, "", "")
}

func (p *Panel) pairQR(w http.ResponseWriter, r *http.Request, u login.User) {
	if err := p.cfg.Sessions.PairQR(r.Context(), u.TenantID); err != nil {
		p.pairFailed(w, r, u, "", err)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

func (p *Panel) pairFailed(w http.ResponseWriter, r *http.Request, u login.User, phone string, err error) {
	var msg string
	switch {
	case errors.Is(err, sessions.ErrInvalidPhone):
		msg = "Enter your number with the country code, digits only (for example 5511987654321)."
	case errors.Is(err, sessions.ErrCapacity):
		msg = "All beta slots are taken right now. You are on the waitlist: try again later."
	case errors.Is(err, sessions.ErrAlreadyPaired):
		msg = "This account already has a linked number. Unpair it first."
	case errors.Is(err, sessions.ErrAlreadyPairing):
		msg = "A pairing is already starting. Wait a few seconds."
	default:
		p.cfg.Log.Error("web: pair", "tenant", u.TenantID, "err", err)
		msg = "Could not start the pairing with WhatsApp. Please try again in a minute."
	}
	p.renderDashboard(w, r, u, "", phone, msg)
}

func (p *Panel) unpair(w http.ResponseWriter, r *http.Request, u login.User) {
	if err := p.cfg.Sessions.Logout(r.Context(), u.TenantID); err != nil {
		p.fail(w, "unpair", err)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// --- connected apps

// apps is the old address of the list of connected apps, now part of the connect page.
func (p *Panel) apps(w http.ResponseWriter, r *http.Request, _ login.User) {
	http.Redirect(w, r, "/connect", http.StatusSeeOther)
}

func (p *Panel) revokeApp(w http.ResponseWriter, r *http.Request, u login.User) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := p.cfg.OAuth.RevokeGrant(r.Context(), u.TenantID, id); err != nil && !errors.Is(err, oauth.ErrNotFound) {
		p.fail(w, "revoke grant", err)
		return
	}
	http.Redirect(w, r, "/connect", http.StatusSeeOther)
}

// --- API tokens

type tokensData struct {
	Tokens     []oauth.APIToken
	NewToken   string
	NewName    string
	MaxNameLen int
}

func (p *Panel) tokens(w http.ResponseWriter, r *http.Request, u login.User) {
	p.renderTokens(w, r, u, tokensData{}, "")
}

func (p *Panel) renderTokens(w http.ResponseWriter, r *http.Request, u login.User, d tokensData, errMsg string) {
	list, err := p.cfg.OAuth.ListAPITokens(r.Context(), u.TenantID)
	if err != nil {
		p.fail(w, "list api tokens", err)
		return
	}
	d.Tokens, d.MaxNameLen = list, oauth.MaxTokenNameLen
	pg := p.userPage(u, "API keys", d)
	pg.Error = errMsg
	p.render(w, "tokens", http.StatusOK, pg)
}

func (p *Panel) createToken(w http.ResponseWriter, r *http.Request, u login.User) {
	scopes := []string{oauth.ScopeRead}
	if r.PostFormValue("send") == "on" {
		scopes = append(scopes, oauth.ScopeSend)
	}
	t, plain, err := p.cfg.OAuth.CreateAPIToken(r.Context(), u.TenantID, u.ID, r.PostFormValue("name"), scopes)
	if errors.Is(err, oauth.ErrTokenName) {
		p.renderTokens(w, r, u, tokensData{}, fmt.Sprintf("Give the key a name of 1 to %d characters.", oauth.MaxTokenNameLen))
		return
	}
	if err != nil {
		p.fail(w, "create api token", err)
		return
	}
	p.renderTokens(w, r, u, tokensData{NewToken: plain, NewName: t.Name}, "")
}

func (p *Panel) revokeToken(w http.ResponseWriter, r *http.Request, u login.User) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := p.cfg.OAuth.RevokeAPIToken(r.Context(), u.TenantID, id); err != nil && !errors.Is(err, oauth.ErrNotFound) {
		p.fail(w, "revoke api token", err)
		return
	}
	http.Redirect(w, r, "/tokens", http.StatusSeeOther)
}

// --- connection instructions

type connectData struct {
	URL    string
	Grants []oauth.Grant
	// Unpaired: no WhatsApp number is linked, so an agent would have nothing to read.
	Unpaired bool
}

func (p *Panel) connect(w http.ResponseWriter, r *http.Request, u login.User) {
	grants, err := p.cfg.OAuth.ListGrants(r.Context(), u.TenantID)
	if err != nil {
		p.fail(w, "list grants", err)
		return
	}
	st, err := p.cfg.Sessions.State(r.Context(), u.TenantID)
	if err != nil {
		p.fail(w, "session state", err)
		return
	}
	p.render(w, "connect", http.StatusOK, p.userPage(u, "Agents",
		connectData{URL: p.cfg.BaseURL + "/mcp", Grants: grants, Unpaired: !st.Linked}))
}

// --- account

// deleteWord is what the user types to confirm deleting the account.
const deleteWord = "delete"

func (p *Panel) account(w http.ResponseWriter, r *http.Request, u login.User) {
	p.render(w, "account", http.StatusOK, p.userPage(u, "Account", deleteWord))
}

func (p *Panel) deleteAccount(w http.ResponseWriter, r *http.Request, u login.User) {
	if strings.TrimSpace(r.PostFormValue("confirm")) != deleteWord {
		pg := p.userPage(u, "Account", deleteWord)
		pg.Error = "Type " + deleteWord + " to confirm."
		p.render(w, "account", http.StatusBadRequest, pg)
		return
	}
	if err := p.deleteTenant(r.Context(), u.TenantID); err != nil {
		p.fail(w, "delete account", err)
		return
	}
	p.cfg.Log.Info("account deleted", "tenant", u.TenantID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (p *Panel) deleteTenant(ctx context.Context, tenant uuid.UUID) error {
	if err := p.cfg.Sessions.Logout(ctx, tenant); err != nil && !errors.Is(err, sessions.ErrTenantNotFound) {
		return err
	}
	return p.cfg.Login.DeleteAccount(ctx, tenant)
}
