package app

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Config is the service configuration, read from the environment by ConfigFromEnv.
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
}

// Defaults of the optional settings.
const (
	DefaultMaxTenants        = 20
	DefaultMaxAccounts       = 200
	DefaultRetention         = 7 * 24 * time.Hour
	DefaultAddr              = ":8080"
	DefaultRequestsPerMinute = 60
	DefaultSendsPerDay       = 200
	DefaultRegistersPerHour  = 10
	DefaultMCPSessionIdle    = 30 * time.Minute
	DefaultMCPMaxSessions    = 20
)

// ConfigFromEnv reads the configuration with getenv (os.Getenv in production).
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
		AllowRLSBypass:    getenv("HUB_ALLOW_RLS_BYPASS") == "1",
		TrustProxy:        getenv("HUB_TRUST_PROXY") == "1",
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
	intVar("HUB_MAX_TENANTS", DefaultMaxTenants, &c.MaxTenants)
	intVar("HUB_MAX_ACCOUNTS", DefaultMaxAccounts, &c.MaxAccounts)
	intVar("HUB_RATE_REQUESTS_PER_MINUTE", DefaultRequestsPerMinute, &c.RequestsPerMinute)
	intVar("HUB_RATE_SENDS_PER_DAY", DefaultSendsPerDay, &c.SendsPerDay)
	intVar("HUB_RATE_REGISTERS_PER_HOUR", DefaultRegistersPerHour, &c.RegistersPerHour)
	intVar("HUB_MCP_MAX_SESSIONS", DefaultMCPMaxSessions, &c.MCPMaxSessions)
	if c.MaxTenants == 0 {
		c.MaxTenants = DefaultMaxTenants
	}
	if c.MCPMaxSessions == 0 {
		c.MCPMaxSessions = DefaultMCPMaxSessions
	}
	c.MCPSessionIdle = DefaultMCPSessionIdle
	if v := getenv("HUB_MCP_SESSION_IDLE"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute {
			errs = append(errs, errors.New("HUB_MCP_SESSION_IDLE must be a duration of at least 1m (e.g. 30m)"))
		} else {
			c.MCPSessionIdle = d
		}
	}
	c.Retention = DefaultRetention
	if v := getenv("HUB_RETENTION"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Hour {
			errs = append(errs, errors.New("HUB_RETENTION must be a duration of at least 1h (e.g. 168h)"))
		} else {
			c.Retention = d
		}
	}
	return c, errors.Join(errs...)
}
