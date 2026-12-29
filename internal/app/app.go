// Package app wires Readmark together: database, sessions, bridge, OAuth server, login, MCP, REST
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

	"github.com/LeoFalco/readmark/internal/api"
	"github.com/LeoFalco/readmark/internal/bridge"
	"github.com/LeoFalco/readmark/internal/db"
	"github.com/LeoFalco/readmark/internal/jobs"
	"github.com/LeoFalco/readmark/internal/login"
	readmarkmcp "github.com/LeoFalco/readmark/internal/mcp"
	"github.com/LeoFalco/readmark/internal/oauth"
	"github.com/LeoFalco/readmark/internal/ratelimit"
	"github.com/LeoFalco/readmark/internal/sessions"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/LeoFalco/readmark/internal/uploads"
	"github.com/LeoFalco/readmark/internal/web"
	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

// Options are the parts tests replace.
type Options struct {
	Factory sessions.ClientFactory
	// Providers, when set, replace the GitHub and Google providers built from the Config.
	Providers []login.Provider
	// MCPPollInterval is how often wait_for_messages checks the store; 0 means its default.
	MCPPollInterval time.Duration
	Log             *slog.Logger
}

const jobInterval = time.Hour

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
	MCP *readmarkmcp.Handler
	// Uploads holds the files sent with PUT /uploads/{id} until send_file names them.
	Uploads *uploads.Store
	Handler http.Handler

	opts Options
	log  *slog.Logger
}

// New wires the service on pool, which must be migrated.
func New(cfg Config, pool *pgxpool.Pool, opts Options) (*App, error) {
	if opts.Factory == nil {
		return nil, errors.New("app: no WhatsApp client factory")
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	a := &App{Config: cfg, Pool: pool, opts: opts, log: log}
	a.Store = store.New(pool)
	a.Requests = ratelimit.New(cfg.RequestsPerMinute, time.Minute, time.Now)
	a.Sends = ratelimit.New(cfg.SendsPerDay, 24*time.Hour, time.Now)
	a.Registers = ratelimit.New(cfg.RegistersPerHour, time.Hour, time.Now)
	a.Uploads = uploads.NewStore(uploads.DefaultTTL, uploads.DefaultMaxPerTenant, time.Now)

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
			providers = append(providers, login.GitHub(cfg.GitHubClientID, cfg.GitHubSecret))
		}
		if cfg.GoogleClientID != "" {
			providers = append(providers, login.Google(cfg.GoogleClientID, cfg.GoogleSecret))
		}
	}
	if len(providers) == 0 {
		log.Warn("no login provider configured: nobody can sign in")
	}
	var err error
	a.Login, err = login.New(login.Config{Pool: pool, BaseURL: cfg.BaseURL, SessionKey: cfg.SessionKey,
		Providers: providers, MaxAccounts: cfg.MaxAccounts})
	if err != nil {
		return nil, err
	}
	a.OAuth, err = oauth.New(oauth.Config{Pool: pool, BaseURL: cfg.BaseURL, Sessions: a.Login,
		AllowRegister: func(r *http.Request) (bool, time.Duration) {
			return a.Registers.Allow(ratelimit.ClientIP(r, cfg.TrustProxy))
		}})
	if err != nil {
		return nil, err
	}
	a.Panel, err = web.New(web.Config{BaseURL: cfg.BaseURL, Login: a.Login, Sessions: a.Sessions, OAuth: a.OAuth, Providers: providers, Retention: cfg.Retention, Log: log,
		SentryDSN: cfg.SentryWebDSN, Release: cfg.Release})
	if err != nil {
		return nil, err
	}

	a.Handler = traced(a.routes())
	return a, nil
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	a.OAuth.Register(mux)
	a.Login.Register(mux)
	a.Panel.Register(mux)

	limit := a.Requests.Middleware("requests", func(r *http.Request) (string, bool) {
		id, ok := oauth.TenantID(auth.TokenInfoFromContext(r.Context()))
		if ok {
			SentryUser(r, sentry.User{ID: id.String()})
		}
		return id.String(), ok
	})
	a.MCP = readmarkmcp.NewHandler(readmarkmcp.Deps{Store: a.Store, Bridge: a.Bridge, Log: a.log, PollInterval: a.opts.MCPPollInterval,
		SessionIdle: a.Config.MCPSessionIdle, MaxSessionsPerTenant: a.Config.MCPMaxSessions,
		Uploads: a.Uploads, BaseURL: a.Config.BaseURL})
	mux.Handle("/mcp", a.OAuth.Middleware(limit(a.MCP)))
	// The upload secret authenticates the PUT, so it stays outside the OAuth middleware.
	mux.Handle("PUT /uploads/{id}", &uploads.Handler{Store: a.Uploads, Uploader: a.Bridge, Log: a.log,
		Limit: func(tenant uuid.UUID) error { return a.Requests.Check(tenant.String(), "requests") }})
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

func (a *App) jobs() []jobs.Job {
	return []jobs.Job{
		jobs.Retention(a.Store, a.Config.Retention, jobInterval, time.Now, a.log),
		{Name: "oauth-cleanup", Interval: jobInterval, Run: a.OAuth.Cleanup},
		{Name: "login-cleanup", Interval: jobInterval, Run: a.Login.Cleanup},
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
		jobs.Run(jobsCtx, a.log, jobs.RealTicker, a.jobs()...)
		close(jobsDone)
	}()
	defer func() {
		stopJobs()
		<-jobsDone
	}()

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
