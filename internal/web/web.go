// Package web is the server-rendered panel: the landing page, the dashboard (session status,
// pairing with a phone code, unpairing), the connected OAuth apps, the personal API tokens, the
// MCP connection instructions and account deletion. Pages use html/template and a small embedded
// script for the status polling; nothing loads from a CDN. Every state-changing form carries the
// login CSRF token.
package web

import (
	"context"
	"embed"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/db"
	"github.com/LeoFalco/hub/internal/login"
	"github.com/LeoFalco/hub/internal/oauth"
	"github.com/LeoFalco/hub/internal/sessions"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static
var staticFiles embed.FS

// Provider is a login option shown on the landing page.
type Provider struct {
	Name  string // as in /login/{name}
	Label string
}

// Forgetter drops what the bridge keeps in memory for a deleted tenant; *bridge.Service is one.
type Forgetter interface {
	Forget(tenantID uuid.UUID)
}

// Config configures the panel.
type Config struct {
	Pool     *pgxpool.Pool
	BaseURL  string
	Login    *login.Service
	Sessions *sessions.Manager
	OAuth    *oauth.Server
	// Bridge, when set, forgets a deleted tenant.
	Bridge    Forgetter
	Providers []Provider
	// MaxTenants is the number of paired sessions (HUB_MAX_TENANTS); MaxAccounts the number of
	// accounts login accepts (0: no cap). The landing page shows the waitlist notice when full.
	MaxTenants  int
	MaxAccounts int
	Log         *slog.Logger
}

// Panel serves the panel pages.
type Panel struct {
	cfg   Config
	pages map[string]*template.Template
}

var pageNames = []string{"landing", "dashboard", "apps", "tokens", "connect", "account"}

// New parses the templates and returns the panel.
func New(cfg Config) (*Panel, error) {
	if cfg.Pool == nil || cfg.Login == nil || cfg.Sessions == nil || cfg.OAuth == nil {
		return nil, errors.New("web: pool, login, sessions and oauth are required")
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	p := &Panel{cfg: cfg, pages: map[string]*template.Template{}}
	funcs := template.FuncMap{
		"time": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") },
		"join": strings.Join,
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

// Register adds the panel routes to mux.
func (p *Panel) Register(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFiles, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", staticHandler(http.FileServerFS(static))))
	mux.HandleFunc("GET /{$}", p.landing)
	mux.HandleFunc("GET /dashboard", p.user(p.dashboard))
	mux.HandleFunc("GET /dashboard/status", p.user(p.statusFragment))
	mux.HandleFunc("POST /dashboard/pair", p.form(p.pair))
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

// user requires a signed-in user; without one it sends the browser to the login page.
func (p *Panel) user(h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := p.cfg.Login.CurrentUser(r)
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

// form is user for state-changing posts: it also checks the CSRF token.
func (p *Panel) form(h userHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		u, ok := p.cfg.Login.CurrentUser(r)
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

// page is the data every page gets.
type page struct {
	Title   string
	Active  string
	User    *login.User
	CSRF    string
	BaseURL string
	Error   string
	Notice  string
	Data    any
}

func (p *Panel) render(w http.ResponseWriter, name string, status int, pg page) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy",
		"default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	pg.BaseURL = p.cfg.BaseURL
	w.WriteHeader(status)
	tmpl := "layout.html"
	if name == "status" {
		tmpl, name = "status", "dashboard"
	}
	if err := p.pages[name].ExecuteTemplate(w, tmpl, pg); err != nil {
		p.cfg.Log.Error("web: render", "page", name, "err", err)
	}
}

func (p *Panel) userPage(u login.User, title, active string, data any) page {
	return page{Title: title, Active: active, User: &u, CSRF: p.cfg.Login.CSRFToken(u), Data: data}
}

func (p *Panel) fail(w http.ResponseWriter, what string, err error) {
	p.cfg.Log.Error("web: "+what, "err", err)
	http.Error(w, "something went wrong; please try again", http.StatusInternalServerError)
}

// --- landing

type landingData struct {
	Providers  []Provider
	SlotsFull  bool
	SignupFull bool
}

func (p *Panel) landing(w http.ResponseWriter, r *http.Request) {
	if _, ok := p.cfg.Login.CurrentUser(r); ok {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
		return
	}
	d := landingData{Providers: p.cfg.Providers}
	ctx := r.Context()
	var used, accounts int
	if err := p.cfg.Pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM tenants WHERE status IN ('pairing', 'connected', 'disconnected') OR device_jid IS NOT NULL),
			(SELECT count(DISTINCT tenant_id) FROM identities)`).Scan(&used, &accounts); err != nil {
		p.cfg.Log.Error("web: capacity", "err", err)
	} else {
		d.SlotsFull = p.cfg.MaxTenants > 0 && used >= p.cfg.MaxTenants
		d.SignupFull = p.cfg.MaxAccounts > 0 && accounts >= p.cfg.MaxAccounts
	}
	p.render(w, "landing", http.StatusOK, page{Title: "hub", Data: d})
}

// --- dashboard

type dashboardData struct {
	Status Status
	Code   string
	Phone  string
}

// Status is the session status as the panel shows it.
type Status struct {
	State    sessions.Status
	Label    string
	Help     string
	Paired   bool // a device is linked or linking: offer unpairing
	CanPair  bool
	Phone    string
	PairedAt *time.Time
}

func (p *Panel) status(ctx context.Context, tenant uuid.UUID) (Status, error) {
	var s Status
	var phone *string
	var state string
	var device bool
	err := p.cfg.Pool.QueryRow(ctx, "SELECT status, phone, paired_at, device_jid IS NOT NULL FROM tenants WHERE id = $1",
		tenant).Scan(&state, &phone, &s.PairedAt, &device)
	if err != nil {
		return s, err
	}
	s.State = sessions.Status(state)
	if phone != nil && len(*phone) > 4 {
		s.Phone = "+" + strings.Repeat("*", len(*phone)-4) + (*phone)[len(*phone)-4:]
	}
	switch s.State {
	case sessions.StatusConnected:
		s.Label, s.Help = "Connected", "Your number is linked and the hub is receiving messages."
	case sessions.StatusDisconnected:
		s.Label, s.Help = "Disconnected", "The link exists but the connection dropped; the hub keeps retrying."
	case sessions.StatusPairing:
		s.Label, s.Help = "Waiting for the code", "Type the pairing code on your phone. It expires after a few minutes."
	case sessions.StatusLoggedOut:
		s.Label, s.Help = "Logged out", "The device was unlinked. Pair again to reconnect."
	default:
		s.Label, s.Help = "Not paired", "Pair your number to start."
	}
	s.Paired = device || s.State == sessions.StatusPairing
	s.CanPair = !device
	return s, nil
}

func (p *Panel) dashboard(w http.ResponseWriter, r *http.Request, u login.User) {
	p.renderDashboard(w, r, u, http.StatusOK, "", "", "")
}

func (p *Panel) renderDashboard(w http.ResponseWriter, r *http.Request, u login.User, status int, code, phone, errMsg string) {
	st, err := p.status(r.Context(), u.TenantID)
	if err != nil {
		p.fail(w, "status", err)
		return
	}
	pg := p.userPage(u, "Dashboard", "dashboard", dashboardData{Status: st, Code: code, Phone: phone})
	pg.Error = errMsg
	p.render(w, "dashboard", status, pg)
}

func (p *Panel) statusFragment(w http.ResponseWriter, r *http.Request, u login.User) {
	st, err := p.status(r.Context(), u.TenantID)
	if err != nil {
		p.fail(w, "status", err)
		return
	}
	p.render(w, "status", http.StatusOK, page{Data: dashboardData{Status: st}})
}

func (p *Panel) pair(w http.ResponseWriter, r *http.Request, u login.User) {
	phone := r.PostFormValue("phone")
	code, err := p.cfg.Sessions.Pair(r.Context(), u.TenantID, phone)
	var msg string
	switch {
	case err == nil:
		p.renderDashboard(w, r, u, http.StatusOK, code, "", "")
		return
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
		msg = "Could not get a pairing code from WhatsApp. Please try again in a minute."
	}
	p.renderDashboard(w, r, u, http.StatusOK, "", phone, msg)
}

func (p *Panel) unpair(w http.ResponseWriter, r *http.Request, u login.User) {
	if err := p.cfg.Sessions.Logout(r.Context(), u.TenantID); err != nil {
		p.fail(w, "unpair", err)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// --- connected apps

func (p *Panel) apps(w http.ResponseWriter, r *http.Request, u login.User) {
	grants, err := p.cfg.OAuth.ListGrants(r.Context(), u.TenantID)
	if err != nil {
		p.fail(w, "list grants", err)
		return
	}
	p.render(w, "apps", http.StatusOK, p.userPage(u, "Connected apps", "apps", grants))
}

func (p *Panel) revokeApp(w http.ResponseWriter, r *http.Request, u login.User) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err == nil {
		err = p.cfg.OAuth.RevokeGrant(r.Context(), u.TenantID, id)
	}
	if err != nil && !errors.Is(err, oauth.ErrNotFound) {
		p.fail(w, "revoke grant", err)
		return
	}
	http.Redirect(w, r, "/apps", http.StatusSeeOther)
}

// --- API tokens

type tokensData struct {
	Tokens   []oauth.APIToken
	NewToken string
	NewName  string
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
	d.Tokens = list
	pg := p.userPage(u, "API tokens", "tokens", d)
	pg.Error = errMsg
	p.render(w, "tokens", http.StatusOK, pg)
}

func (p *Panel) createToken(w http.ResponseWriter, r *http.Request, u login.User) {
	scopes := []string{oauth.ScopeRead}
	if r.PostFormValue("send") == "on" {
		scopes = append(scopes, oauth.ScopeSend)
	}
	t, plain, err := p.cfg.OAuth.CreateAPIToken(r.Context(), u.TenantID, u.ID, r.PostFormValue("name"), scopes)
	if err != nil {
		p.renderTokens(w, r, u, tokensData{}, "Give the token a name of 1 to 100 characters.")
		return
	}
	p.renderTokens(w, r, u, tokensData{NewToken: plain, NewName: t.Name}, "")
}

func (p *Panel) revokeToken(w http.ResponseWriter, r *http.Request, u login.User) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err == nil {
		err = p.cfg.OAuth.RevokeAPIToken(r.Context(), u.TenantID, id)
	}
	if err != nil && !errors.Is(err, oauth.ErrNotFound) {
		p.fail(w, "revoke api token", err)
		return
	}
	http.Redirect(w, r, "/tokens", http.StatusSeeOther)
}

// --- connection instructions

func (p *Panel) connect(w http.ResponseWriter, r *http.Request, u login.User) {
	p.render(w, "connect", http.StatusOK, p.userPage(u, "Connect an agent", "connect", p.cfg.BaseURL+"/mcp"))
}

// --- account

// DeleteWord is what the user types to confirm deleting the account.
const DeleteWord = "delete"

func (p *Panel) account(w http.ResponseWriter, r *http.Request, u login.User) {
	p.render(w, "account", http.StatusOK, p.userPage(u, "Account", "account", DeleteWord))
}

func (p *Panel) deleteAccount(w http.ResponseWriter, r *http.Request, u login.User) {
	if strings.TrimSpace(r.PostFormValue("confirm")) != DeleteWord {
		pg := p.userPage(u, "Account", "account", DeleteWord)
		pg.Error = "Type " + DeleteWord + " to confirm."
		p.render(w, "account", http.StatusBadRequest, pg)
		return
	}
	if err := p.DeleteTenant(r.Context(), u.TenantID); err != nil {
		p.fail(w, "delete account", err)
		return
	}
	p.cfg.Log.Info("account deleted", "tenant", u.TenantID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// DeleteTenant unlinks the tenant's device and deletes the tenant with everything it owns: users,
// identities, web sessions, chats, messages, contacts, polls, OAuth grants and API tokens (all
// ON DELETE CASCADE).
func (p *Panel) DeleteTenant(ctx context.Context, tenant uuid.UUID) error {
	if err := p.cfg.Sessions.Logout(ctx, tenant); err != nil && !errors.Is(err, sessions.ErrTenantNotFound) {
		return err
	}
	if p.cfg.Bridge != nil {
		p.cfg.Bridge.Forget(tenant)
	}
	return db.WithTenant(ctx, p.cfg.Pool, tenant, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM tenants WHERE id = $1", tenant)
		return err
	})
}
