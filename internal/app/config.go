package app

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/LeoFalco/readmark/internal/db"
	"github.com/LeoFalco/readmark/internal/sessions"
)

type Config struct {
	// DatabaseURL is Readmark's Postgres (READMARK_DATABASE_URL). Its role must not bypass row level
	// security unless AllowRLSBypass.
	DatabaseURL string
	// DeviceDatabaseURL is where whatsmeow keeps its device store (READMARK_DEVICE_DATABASE_URL);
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
	// AllowRLSBypass (READMARK_ALLOW_RLS_BYPASS=1) accepts a superuser or BYPASSRLS role; local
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
	// (READMARK_MCP_SESSION_IDLE); MCPMaxSessions caps the live MCP sessions per tenant
	// (READMARK_MCP_MAX_SESSIONS), closing the least recently used one when a new one opens.
	MCPSessionIdle time.Duration
	MCPMaxSessions int
	// SentryDSN (READMARK_SENTRY_DSN) turns on error, trace and log reporting for Readmark, and
	// SentryWebDSN (READMARK_SENTRY_WEB_DSN) for the panel in the browser; empty means off.
	// SentryTracesSampleRate (READMARK_SENTRY_TRACES_SAMPLE_RATE, 0 to 1) is the share of requests
	// traced.
	SentryDSN              string
	SentryWebDSN           string
	SentryTracesSampleRate float64
	// Release (READMARK_RELEASE) is the commit the image was built from, for Sentry.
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
		DatabaseURL:       getenv("READMARK_DATABASE_URL"),
		DeviceDatabaseURL: getenv("READMARK_DEVICE_DATABASE_URL"),
		BaseURL:           strings.TrimSuffix(getenv("READMARK_BASE_URL"), "/"),
		SessionKey:        []byte(getenv("READMARK_SESSION_KEY")),
		GitHubClientID:    getenv("READMARK_GITHUB_CLIENT_ID"),
		GitHubSecret:      getenv("READMARK_GITHUB_CLIENT_SECRET"),
		GoogleClientID:    getenv("READMARK_GOOGLE_CLIENT_ID"),
		GoogleSecret:      getenv("READMARK_GOOGLE_CLIENT_SECRET"),
		Addr:              getenv("READMARK_ADDR"),
		AllowRLSBypass:    getenv(db.EnvAllowRLSBypass) == "1",
		TrustProxy:        getenv("READMARK_TRUST_PROXY") == "1",
		SentryDSN:         getenv("READMARK_SENTRY_DSN"),
		SentryWebDSN:      getenv("READMARK_SENTRY_WEB_DSN"),
		Release:           getenv("READMARK_RELEASE"),

		SentryTracesSampleRate: 1,
	}
	var errs []error
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("READMARK_DATABASE_URL is required"))
	}
	if c.DeviceDatabaseURL == "" {
		c.DeviceDatabaseURL = c.DatabaseURL
	}
	if u, err := url.Parse(c.BaseURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		errs = append(errs, errors.New("READMARK_BASE_URL must be an http(s) URL"))
	}
	if len(c.SessionKey) < 32 {
		errs = append(errs, errors.New("READMARK_SESSION_KEY must have at least 32 bytes"))
	}
	if (c.GitHubClientID == "") != (c.GitHubSecret == "") {
		errs = append(errs, errors.New("set both READMARK_GITHUB_CLIENT_ID and READMARK_GITHUB_CLIENT_SECRET, or neither"))
	}
	if (c.GoogleClientID == "") != (c.GoogleSecret == "") {
		errs = append(errs, errors.New("set both READMARK_GOOGLE_CLIENT_ID and READMARK_GOOGLE_CLIENT_SECRET, or neither"))
	}
	if c.Addr == "" {
		c.Addr = DefaultAddr
	}
	if v := getenv("READMARK_SENTRY_TRACES_SAMPLE_RATE"); v != "" {
		rate, err := strconv.ParseFloat(v, 64)
		if err != nil || rate < 0 || rate > 1 {
			errs = append(errs, errors.New("READMARK_SENTRY_TRACES_SAMPLE_RATE must be a number from 0 to 1"))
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
	intVar("READMARK_MAX_TENANTS", sessions.DefaultMaxTenants, &c.MaxTenants)
	intVar("READMARK_MAX_ACCOUNTS", DefaultMaxAccounts, &c.MaxAccounts)
	intVar("READMARK_RATE_REQUESTS_PER_MINUTE", DefaultRequestsPerMinute, &c.RequestsPerMinute)
	intVar("READMARK_RATE_SENDS_PER_DAY", DefaultSendsPerDay, &c.SendsPerDay)
	intVar("READMARK_RATE_REGISTERS_PER_HOUR", DefaultRegistersPerHour, &c.RegistersPerHour)
	intVar("READMARK_MCP_MAX_SESSIONS", DefaultMCPMaxSessions, &c.MCPMaxSessions)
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
	durVar("READMARK_MCP_SESSION_IDLE", DefaultMCPSessionIdle, time.Minute, &c.MCPSessionIdle)
	durVar("READMARK_RETENTION", DefaultRetention, time.Hour, &c.Retention)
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
