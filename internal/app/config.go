package app

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/db"
	"github.com/LeoFalco/hub/internal/sessions"
)

type Config struct {
	// DatabaseURL is the hub's Postgres (HUB_DATABASE_URL). Its role must not bypass row level
	// security unless AllowRLSBypass.
	DatabaseURL string
	// DeviceDatabaseURL is where whatsmeow keeps its device store (HUB_DEVICE_DATABASE_URL);
	// default DatabaseURL. It may use a more privileged role: only the sessions manager uses it.
	DeviceDatabaseURL string
	BaseURL           string
	SessionKey        []byte
	GitHubClientID    string
	GitHubSecret      string
	GoogleClientID    string
	GoogleSecret      string
	// MaxTenants caps paired sessions; MaxAccounts caps accounts (0: no cap).
	MaxTenants  int
	MaxAccounts int
	Retention   time.Duration
	Addr        string
	// AllowRLSBypass (HUB_ALLOW_RLS_BYPASS=1) accepts a superuser or BYPASSRLS role; local
	// development only.
	AllowRLSBypass bool
	// Limits: requests per minute per tenant on /mcp and /v1, sends per day per tenant, client
	// registrations per hour per IP. 0 disables a limit.
	RequestsPerMinute int
	SendsPerDay       int
	RegistersPerHour  int
	// TrustProxy takes the client IP from the last X-Forwarded-For entry (behind Caddy).
	TrustProxy bool
	// MCPSessionIdle closes an MCP session after this long without a request
	// (HUB_MCP_SESSION_IDLE); MCPMaxSessions caps the live MCP sessions per tenant
	// (HUB_MCP_MAX_SESSIONS), closing the least recently used one when a new one opens.
	MCPSessionIdle time.Duration
	MCPMaxSessions int
	// SentryDSN (HUB_SENTRY_DSN) turns on error, trace and log reporting for the hub, and
	// SentryWebDSN (HUB_SENTRY_WEB_DSN) for the panel in the browser; empty means off.
	// SentryTracesSampleRate (HUB_SENTRY_TRACES_SAMPLE_RATE, 0 to 1) is the share of requests traced.
	SentryDSN              string
	SentryWebDSN           string
	SentryTracesSampleRate float64
	// Release (HUB_RELEASE) is the commit the image was built from, for Sentry.
	Release string
}

const (
	DefaultMaxAccounts       = 200
	DefaultRetention         = 7 * 24 * time.Hour
	DefaultAddr              = ":8080"
	DefaultRequestsPerMinute = 60
	DefaultSendsPerDay       = 200
	DefaultRegistersPerHour  = 10
	DefaultMCPSessionIdle    = 30 * time.Minute
	DefaultMCPMaxSessions    = 20
)

func ConfigFromEnv(getenv func(string) string) (Config, error) {
	c := Config{
		DatabaseURL:       getenv("HUB_DATABASE_URL"),
		DeviceDatabaseURL: getenv("HUB_DEVICE_DATABASE_URL"),
		BaseURL:           strings.TrimSuffix(getenv("HUB_BASE_URL"), "/"),
		SessionKey:        []byte(getenv("HUB_SESSION_KEY")),
		GitHubClientID:    getenv("HUB_GITHUB_CLIENT_ID"),
		GitHubSecret:      getenv("HUB_GITHUB_CLIENT_SECRET"),
		GoogleClientID:    getenv("HUB_GOOGLE_CLIENT_ID"),
		GoogleSecret:      getenv("HUB_GOOGLE_CLIENT_SECRET"),
		Addr:              getenv("HUB_ADDR"),
		AllowRLSBypass:    getenv(db.EnvAllowRLSBypass) == "1",
		TrustProxy:        getenv("HUB_TRUST_PROXY") == "1",
		SentryDSN:         getenv("HUB_SENTRY_DSN"),
		SentryWebDSN:      getenv("HUB_SENTRY_WEB_DSN"),
		Release:           getenv("HUB_RELEASE"),

		SentryTracesSampleRate: 1,
	}
	var errs []error
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("HUB_DATABASE_URL is required"))
	}
	if c.DeviceDatabaseURL == "" {
		c.DeviceDatabaseURL = c.DatabaseURL
	}
	if u, err := url.Parse(c.BaseURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		errs = append(errs, errors.New("HUB_BASE_URL must be an http(s) URL"))
	}
	if len(c.SessionKey) < 32 {
		errs = append(errs, errors.New("HUB_SESSION_KEY must have at least 32 bytes"))
	}
	if (c.GitHubClientID == "") != (c.GitHubSecret == "") {
		errs = append(errs, errors.New("set both HUB_GITHUB_CLIENT_ID and HUB_GITHUB_CLIENT_SECRET, or neither"))
	}
	if (c.GoogleClientID == "") != (c.GoogleSecret == "") {
		errs = append(errs, errors.New("set both HUB_GOOGLE_CLIENT_ID and HUB_GOOGLE_CLIENT_SECRET, or neither"))
	}
	if c.Addr == "" {
		c.Addr = DefaultAddr
	}
	if v := getenv("HUB_SENTRY_TRACES_SAMPLE_RATE"); v != "" {
		rate, err := strconv.ParseFloat(v, 64)
		if err != nil || rate < 0 || rate > 1 {
			errs = append(errs, errors.New("HUB_SENTRY_TRACES_SAMPLE_RATE must be a number from 0 to 1"))
		}
		c.SentryTracesSampleRate = rate
	}
	intVar := func(name string, def int, dst *int) {
		v := getenv(name)
		if v == "" {
			*dst = def
			return
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			errs = append(errs, fmt.Errorf("%s must be a non-negative integer", name))
			return
		}
		*dst = n
	}
	intVar("HUB_MAX_TENANTS", sessions.DefaultMaxTenants, &c.MaxTenants)
	intVar("HUB_MAX_ACCOUNTS", DefaultMaxAccounts, &c.MaxAccounts)
	intVar("HUB_RATE_REQUESTS_PER_MINUTE", DefaultRequestsPerMinute, &c.RequestsPerMinute)
	intVar("HUB_RATE_SENDS_PER_DAY", DefaultSendsPerDay, &c.SendsPerDay)
	intVar("HUB_RATE_REGISTERS_PER_HOUR", DefaultRegistersPerHour, &c.RegistersPerHour)
	intVar("HUB_MCP_MAX_SESSIONS", DefaultMCPMaxSessions, &c.MCPMaxSessions)
	if c.MaxTenants == 0 {
		c.MaxTenants = sessions.DefaultMaxTenants
	}
	if c.MCPMaxSessions == 0 {
		c.MCPMaxSessions = DefaultMCPMaxSessions
	}
	durVar := func(name string, def, min time.Duration, dst *time.Duration) {
		*dst = def
		v := getenv(name)
		if v == "" {
			return
		}
		d, err := time.ParseDuration(v)
		if err != nil || d < min {
			errs = append(errs, fmt.Errorf("%s must be a duration of at least %s (e.g. %s)", name, shortDuration(min), shortDuration(def)))
			return
		}
		*dst = d
	}
	durVar("HUB_MCP_SESSION_IDLE", DefaultMCPSessionIdle, time.Minute, &c.MCPSessionIdle)
	durVar("HUB_RETENTION", DefaultRetention, time.Hour, &c.Retention)
	return c, errors.Join(errs...)
}

// shortDuration writes d without the zero units time.Duration.String keeps ("1h", not "1h0m0s").
func shortDuration(d time.Duration) string {
	s := d.String()
	s = strings.TrimSuffix(s, "0s")
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
