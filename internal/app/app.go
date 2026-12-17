// Package app wires the hub together: database, sessions, bridge, OAuth server, login, MCP, REST
// API, panel, rate limits and background jobs, behind one HTTP handler.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/LeoFalco/hub/internal/api"
	"github.com/LeoFalco/hub/internal/bridge"
	"github.com/LeoFalco/hub/internal/db"
	"github.com/LeoFalco/hub/internal/jobs"
	"github.com/LeoFalco/hub/internal/login"
	hubmcp "github.com/LeoFalco/hub/internal/mcp"
	"github.com/LeoFalco/hub/internal/oauth"
	"github.com/LeoFalco/hub/internal/ratelimit"
	"github.com/LeoFalco/hub/internal/sessions"
	"github.com/LeoFalco/hub/internal/store"
	"github.com/LeoFalco/hub/internal/web"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

// Options are the parts tests replace.
type Options struct {
	// Factory creates the WhatsApp clients. Required.
	Factory sessions.ClientFactory
	// Providers, when set, replace the GitHub and Google providers built from the Config.
	Providers []login.Provider
	// LoginHTTPClient is used for the upstream login calls; nil means the default.
	LoginHTTPClient *http.Client
	// Now is the clock of the OAuth server, login, rate limits and retention; nil means time.Now.
	Now func() time.Time
	// MCPPollInterval is how often wait_for_messages checks the store; 0 means its default.
	MCPPollInterval time.Duration
	// JobInterval is how often the background jobs run; 0 means an hour.
	JobInterval time.Duration
	// Ticker drives the background jobs; nil means real time.
	Ticker jobs.Ticker
	Log    *slog.Logger
}

// App is the wired service.
type App struct {
	Config   Config
	Pool     *pgxpool.Pool
	Store    *store.Store
	Sessions *sessions.Manager
	Bridge   *bridge.Service
	OAuth    *oauth.Server
	Login    *login.Service
	Panel    *web.Panel
	// Requests limits /mcp and /v1 per tenant, Sends the messages per tenant, Registers the
	// dynamic client registrations per IP.
	Requests, Sends, Registers *ratelimit.Limiter
	// MCP serves /mcp; Serve closes its sessions on shutdown.
	MCP *hubmcp.Handler
	// Handler serves every route.
	Handler http.Handler

	opts Options
	log  *slog.Logger
}

// New wires the service on pool, which must be migrated.
func New(cfg Config, pool *pgxpool.Pool, opts Options) (*App, error) {
	if opts.Factory == nil {
		return nil, errors.New("app: no WhatsApp client factory")
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.JobInterval <= 0 {
		opts.JobInterval = time.Hour
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	a := &App{Config: cfg, Pool: pool, opts: opts, log: log}
	a.Store = store.New(pool)
	a.Requests = ratelimit.New(cfg.RequestsPerMinute, time.Minute, opts.Now)
	a.Sends = ratelimit.New(cfg.SendsPerDay, 24*time.Hour, opts.Now)
	a.Registers = ratelimit.New(cfg.RegistersPerHour, time.Hour, opts.Now)

	// The manager's event hook and the bridge's client source point at each other.
	var br *bridge.Service
	a.Sessions = sessions.NewManager(pool, opts.Factory, sessions.Options{
		MaxTenants: cfg.MaxTenants,
		Log:        log,
		OnEvent: func(tenantID uuid.UUID, client sessions.Client, evt any) {
			br.HandleEvent(tenantID, client, evt)
		},
	})
	br = bridge.New(a.Store, a.Sessions, log)
	br.SetSendGuard(func(_ context.Context, tenantID uuid.UUID) error {
		return a.Sends.Check(tenantID.String(), "sends")
	})
	a.Bridge = br

	providers := opts.Providers
	if providers == nil {
		if cfg.GitHubClientID != "" {
			providers = append(providers, login.GitHub(cfg.GitHubClientID, cfg.GitHubSecret, "https://api.github.com"))
		}
		if cfg.GoogleClientID != "" {
			providers = append(providers, login.Google(cfg.GoogleClientID, cfg.GoogleSecret, "https://openidconnect.googleapis.com/v1/userinfo"))
		}
	}
	if len(providers) == 0 {
		log.Warn("no login provider configured: nobody can sign in")
	}
	var err error
	a.Login, err = login.New(login.Config{Pool: pool, BaseURL: cfg.BaseURL, SessionKey: cfg.SessionKey,
		Providers: providers, MaxTenants: cfg.MaxAccounts, HTTPClient: opts.LoginHTTPClient, Now: opts.Now})
	if err != nil {
		return nil, err
	}
	a.OAuth, err = oauth.New(oauth.Config{Pool: pool, BaseURL: cfg.BaseURL, Sessions: a.Login, Now: opts.Now,
		AllowRegister: func(r *http.Request) bool {
			ok, _ := a.Registers.Allow(ratelimit.ClientIP(r, cfg.TrustProxy))
			return ok
		}})
	if err != nil {
		return nil, err
	}
	var links []web.Provider
	for _, p := range providers {
		links = append(links, web.Provider{Name: p.Name, Label: p.Label})
	}
	a.Panel, err = web.New(web.Config{Pool: pool, BaseURL: cfg.BaseURL, Login: a.Login, Sessions: a.Sessions, OAuth: a.OAuth,
		Bridge: br, Providers: links, MaxTenants: cfg.MaxTenants, MaxAccounts: cfg.MaxAccounts, Log: log})
	if err != nil {
		return nil, err
	}

	a.Handler = a.routes()
	return a, nil
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	a.OAuth.Register(mux)
	a.Login.Register(mux)
	a.Panel.Register(mux)

	limit := a.Requests.Middleware("requests", func(r *http.Request) (string, bool) {
		id, ok := oauth.TenantID(auth.TokenInfoFromContext(r.Context()))
		return id.String(), ok
	})
	a.MCP = hubmcp.NewHandler(hubmcp.Deps{Store: a.Store, Bridge: a.Bridge, Log: a.log, PollInterval: a.opts.MCPPollInterval,
		SessionIdle: a.Config.MCPSessionIdle, MaxSessionsPerTenant: a.Config.MCPMaxSessions})
	mux.Handle("/mcp", a.OAuth.Middleware(limit(a.MCP)))
	apiHandler := api.NewHandler(api.Deps{Store: a.Store, Bridge: a.Bridge, Sessions: a.Sessions, Log: a.log})
	mux.Handle("/v1/", a.OAuth.Middleware(limit(apiHandler)))
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.HandleFunc("GET /livez", livez)
	return mux
}

// livez answers 200 while the process serves HTTP, without touching the database: the container
// healthcheck uses it so it does not ping the database every 30 seconds.
func livez(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintln(w, "ok")
}

// healthz answers 200 when the database answers a ping, 503 otherwise. It needs no auth.
func (a *App) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := a.Pool.Ping(ctx); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintln(w, "database unavailable")
		return
	}
	fmt.Fprintln(w, "ok")
}

// Jobs returns the background jobs: retention and OAuth cleanup.
func (a *App) Jobs() []jobs.Job {
	return []jobs.Job{
		jobs.Retention(a.Store, a.Config.Retention, a.opts.JobInterval, a.opts.Now, a.log),
		{Name: "oauth-cleanup", Interval: a.opts.JobInterval, Run: a.OAuth.Cleanup},
	}
}

// Serve starts the paired sessions, the background jobs and the HTTP server on ln, and runs until
// ctx ends. Then it stops accepting requests, cancels the running ones (so streams and long polls
// such as wait_for_messages end at once instead of holding the shutdown), closes the MCP sessions,
// waits up to shutdownTimeout for the handlers to return, stops the jobs and disconnects every
// WhatsApp session.
func (a *App) Serve(ctx context.Context, ln net.Listener, shutdownTimeout time.Duration) error {
	started, err := a.Sessions.StartAll(ctx)
	if err != nil {
		return err
	}
	a.log.Info("sessions started", "count", started)
	defer a.Sessions.Close()

	jobsCtx, stopJobs := context.WithCancel(context.Background())
	jobsDone := make(chan struct{})
	go func() {
		jobs.Run(jobsCtx, a.log, a.opts.Ticker, a.Jobs()...)
		close(jobsDone)
	}()
	defer func() {
		stopJobs()
		<-jobsDone
	}()

	// Every request context derives from base, which shutdown cancels.
	base, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	srv := &http.Server{
		Handler:           a.Handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		// No WriteTimeout: MCP responses stream (wait_for_messages, SSE).
		BaseContext: func(net.Listener) context.Context { return base },
	}
	// Shutdown runs these once it has closed the listener.
	srv.RegisterOnShutdown(cancelRequests)
	srv.RegisterOnShutdown(a.MCP.Close)
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	a.log.Info("listening", "addr", ln.Addr().String())

	select {
	case err := <-errc:
		return fmt.Errorf("app: serve: %w", err)
	case <-ctx.Done():
	}
	a.log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		a.log.Warn("shutdown did not finish in time; closing connections", "err", err)
		srv.Close()
	}
	return nil
}

// Run is the whole service: open and migrate the database, refuse a role that bypasses row level
// security, open the device store, wire the app and serve on cfg.Addr until ctx ends.
func Run(ctx context.Context, cfg Config, log *slog.Logger) error {
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	if cfg.AllowRLSBypass {
		log.Warn(db.EnvAllowRLSBypass + "=1: not checking that the database role is bound by row level security; local development only")
	} else if err := db.EnsureNoRLSBypass(ctx, pool); err != nil {
		return err
	}

	factory, err := sessions.NewWhatsmeowFactory(ctx, cfg.DeviceDatabaseURL, sessions.NewLogger(log, "whatsmeow"))
	if err != nil {
		return err
	}
	defer factory.Close()

	a, err := New(cfg, pool, Options{Factory: factory, Log: log})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return err
	}
	return a.Serve(ctx, ln, 15*time.Second)
}
