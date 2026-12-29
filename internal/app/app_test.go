package app_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/app"
	"github.com/LeoFalco/readmark/internal/db"
	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/oauth"
	"github.com/LeoFalco/readmark/internal/sessions"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHealthz(t *testing.T) {
	d := dbtest.Open(t)
	pool, err := db.Open(context.Background(), d.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarnessOn(t, pool, nil)
	if resp, body := h.get("/healthz"); resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != "ok" {
		t.Fatalf("healthz with database: %d %q", resp.StatusCode, body)
	}
	pool.Close()
	if resp, _ := h.get("/healthz"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("healthz with closed pool: %d", resp.StatusCode)
	}
	// livez does not depend on the database.
	if resp, body := h.get("/livez"); resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != "ok" {
		t.Fatalf("livez with closed pool: %d %q", resp.StatusCode, body)
	}
}

// apiToken creates a personal API token of tenant with scopes.
func apiToken(t *testing.T, h *harness, tenant uuid.UUID, scopes ...string) string {
	t.Helper()
	_, plain, err := h.app.OAuth.CreateAPIToken(h.ctx, tenant, uuid.Nil, "test", scopes)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}

func TestRESTWithAPITokens(t *testing.T) {
	h := newHarness(t, nil)
	other := newTenantWithChat(t, h, secretChat, "Secret of B", "b only")
	tenant := h.signIn("rest-user")
	wa := h.pairDirectly(tenant)
	if err := h.app.Store.StoreMessage(h.ctx, tenant, store.Message{ID: "m1", ChatJID: aliceJID, Sender: "5511999990001",
		Content: "hello", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	read := apiToken(t, h, tenant, oauth.ScopeRead)

	resp, body := h.bearer(http.MethodGet, "/v1/chats", read, "")
	var chats struct {
		Chats []struct {
			JID string `json:"jid"`
		} `json:"chats"`
	}
	json.Unmarshal([]byte(body), &chats)
	if resp.StatusCode != http.StatusOK || len(chats.Chats) != 1 || chats.Chats[0].JID != aliceJID {
		t.Fatalf("GET /v1/chats: %d %s", resp.StatusCode, body)
	}
	resp, body = h.bearer(http.MethodGet, "/v1/chats/"+url.PathEscape(aliceJID)+"/messages", read, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"id":"m1"`) {
		t.Fatalf("GET messages: %d %s", resp.StatusCode, body)
	}
	resp, body = h.bearer(http.MethodGet, "/v1/messages/m1?chat="+url.QueryEscape(aliceJID), read, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"content":"hello"`) {
		t.Fatalf("GET message: %d %s", resp.StatusCode, body)
	}
	// Tenant B's message is not found for tenant A.
	if resp, _ := h.bearer(http.MethodGet, "/v1/messages/x-Secret%20of%20B", read, ""); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("other tenant's message: %d", resp.StatusCode)
	}
	resp, body = h.bearer(http.MethodGet, "/v1/session", read, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"status":"connected"`) {
		t.Fatalf("GET /v1/session: %d %s", resp.StatusCode, body)
	}

	sendBody := `{"recipient":"5511999990001","message":"from rest"}`
	resp, body = h.bearer(http.MethodPost, "/v1/messages", read, sendBody)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "wa:send") {
		t.Fatalf("POST with wa:read only: %d %s", resp.StatusCode, body)
	}
	if len(wa.SentMessages()) != 0 {
		t.Fatal("read-only token sent a message")
	}
	send := apiToken(t, h, tenant, oauth.ScopeRead, oauth.ScopeSend)
	resp, body = h.bearer(http.MethodPost, "/v1/messages", send, sendBody)
	if resp.StatusCode != http.StatusOK || len(wa.SentMessages()) != 1 {
		t.Fatalf("POST with wa:send: %d %s", resp.StatusCode, body)
	}

	// No token, a bad token, and a tenant without a session.
	if resp, _ := h.bearer(http.MethodGet, "/v1/chats", "", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	if resp, _ := h.bearer(http.MethodGet, "/v1/chats", "readmark_pat_nope", ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", resp.StatusCode)
	}
	resp, body = h.bearer(http.MethodPost, "/v1/messages", apiToken(t, h, other, oauth.ScopeSend), sendBody)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("send without session: %d %s", resp.StatusCode, body)
	}
}

func TestRequestRateLimit(t *testing.T) {
	h := newHarness(t, func(c *app.Config) { c.RequestsPerMinute = 3 })
	tenant := h.signIn("limited")
	token := apiToken(t, h, tenant, oauth.ScopeRead)
	for i := 1; i <= 3; i++ {
		if resp, body := h.bearer(http.MethodGet, "/v1/chats", token, ""); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: %d %s", i, resp.StatusCode, body)
		}
	}
	resp, body := h.bearer(http.MethodGet, "/v1/chats", token, "")
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" || !strings.Contains(body, "3 requests per minute") {
		t.Fatalf("4th request: %d %q %s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	// /mcp shares the budget.
	if resp, _ := h.bearer(http.MethodPost, "/mcp", token, `{}`); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("/mcp over the limit: %d", resp.StatusCode)
	}
}

func TestSendRateLimit(t *testing.T) {
	h := newHarness(t, func(c *app.Config) { c.SendsPerDay = 2 })
	tenant := h.signIn("sender")
	wa := h.pairDirectly(tenant)
	token := apiToken(t, h, tenant, oauth.ScopeSend)
	body := `{"recipient":"5511999990001","message":"x"}`
	for i := 1; i <= 2; i++ {
		if resp, b := h.bearer(http.MethodPost, "/v1/messages", token, body); resp.StatusCode != http.StatusOK {
			t.Fatalf("send %d: %d %s", i, resp.StatusCode, b)
		}
	}
	resp, b := h.bearer(http.MethodPost, "/v1/messages", token, body)
	if resp.StatusCode != http.StatusTooManyRequests || !strings.Contains(b, "2 sends per day") {
		t.Fatalf("3rd send: %d %s", resp.StatusCode, b)
	}
	if ra, err := strconv.Atoi(resp.Header.Get("Retry-After")); err != nil || ra < 1 {
		t.Fatalf("Retry-After %q", resp.Header.Get("Retry-After"))
	}
	if n := len(wa.SentMessages()); n != 2 {
		t.Fatalf("%d messages reached WhatsApp, want 2", n)
	}
}

func TestRegisterIsLimitedPerIP(t *testing.T) {
	h := newHarness(t, func(c *app.Config) { c.RegistersPerHour = 2 })
	reg := `{"client_name":"x","redirect_uris":["http://127.0.0.1:1/cb"]}`
	for i, want := range []int{http.StatusCreated, http.StatusCreated, http.StatusTooManyRequests} {
		if resp, body := h.bearer(http.MethodPost, "/register", "", reg); resp.StatusCode != want {
			t.Fatalf("registration %d: %d %s", i+1, resp.StatusCode, body)
		}
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{
		"READMARK_DATABASE_URL": "postgres://u:p@h/db",
		"READMARK_BASE_URL":     "https://readmark.example/",
		"READMARK_SESSION_KEY":  strings.Repeat("k", 32),
	}
	c, err := app.ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	// What is unset falls back: the device store to the main database, each limit to its own
	// default, the switches to off. The base URL loses its trailing slash.
	if c.DeviceDatabaseURL != c.DatabaseURL || c.BaseURL != "https://readmark.example" || c.AllowRLSBypass || c.TrustProxy {
		t.Fatalf("unset settings: %+v", c)
	}
	if c.MaxTenants != sessions.DefaultMaxTenants || c.MaxAccounts != app.DefaultMaxAccounts || c.Retention != app.DefaultRetention ||
		c.Addr != app.DefaultAddr || c.RequestsPerMinute != app.DefaultRequestsPerMinute || c.SendsPerDay != app.DefaultSendsPerDay ||
		c.RegistersPerHour != app.DefaultRegistersPerHour || c.MCPSessionIdle != app.DefaultMCPSessionIdle ||
		c.MCPMaxSessions != app.DefaultMCPMaxSessions || c.SentryDSN != "" || c.SentryTracesSampleRate != 1 {
		t.Fatalf("defaults: %+v", c)
	}
	env["READMARK_SENTRY_TRACES_SAMPLE_RATE"] = "2"
	if _, err := app.ConfigFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("a trace sample rate above 1 was accepted")
	}
	env["READMARK_SENTRY_TRACES_SAMPLE_RATE"] = "0.25"
	if c, err = app.ConfigFromEnv(func(k string) string { return env[k] }); err != nil || c.SentryTracesSampleRate != 0.25 {
		t.Fatalf("trace sample rate: %v %v", err, c.SentryTracesSampleRate)
	}
	env["READMARK_MCP_SESSION_IDLE"], env["READMARK_MCP_MAX_SESSIONS"] = "45m", "5"
	if c, err = app.ConfigFromEnv(func(k string) string { return env[k] }); err != nil ||
		c.MCPSessionIdle != 45*time.Minute || c.MCPMaxSessions != 5 {
		t.Fatalf("MCP session settings: %v %+v", err, c)
	}
	env["READMARK_MCP_SESSION_IDLE"] = "1s"
	env["READMARK_RETENTION"] = "10m"
	env["READMARK_GITHUB_CLIENT_ID"] = "only-id"
	delete(env, "READMARK_SESSION_KEY")
	_, err = app.ConfigFromEnv(func(k string) string { return env[k] })
	for _, want := range []string{"READMARK_RETENTION", "READMARK_GITHUB_CLIENT_SECRET", "READMARK_SESSION_KEY", "READMARK_MCP_SESSION_IDLE"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v does not mention %s", err, want)
		}
	}
}

func TestServeShutsDownGracefully(t *testing.T) {
	h := newHarness(t, nil)
	tenant := h.signIn("serving")
	if _, err := h.d.Admin.Exec(h.ctx, "UPDATE tenants SET device_jid = $2, status = 'connected' WHERE id = $1", tenant, deviceJID); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.app.Serve(ctx, ln, 5*time.Second) }()

	url := "http://" + ln.Addr().String() + "/healthz"
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not answer: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, ok := h.app.Sessions.Client(tenant); !ok {
		t.Fatal("Serve did not start the paired session")
	}

	// A long poll in flight must not hold the shutdown.
	transport := &mcp.StreamableClientTransport{Endpoint: "http://" + ln.Addr().String() + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{apiToken(t, h, tenant, oauth.ScopeRead), http.DefaultTransport}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "shutdown"}, nil).Connect(h.ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	waitDone := make(chan struct{})
	go func() {
		cs.CallTool(h.ctx, &mcp.CallToolParams{Name: "wait_for_messages", Arguments: map[string]any{"timeout_seconds": 60}})
		close(waitDone)
	}()
	time.Sleep(300 * time.Millisecond) // let the wait start
	if h.app.MCP.LiveSessions() != 1 {
		t.Fatalf("%d MCP sessions, want 1", h.app.MCP.LiveSessions())
	}

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
	// The shutdown timeout is 5s: returning well before it means nothing held the server.
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Serve took %s to shut down", d)
	}
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("wait_for_messages still running after shutdown")
	}
	if n := h.app.MCP.LiveSessions(); n != 0 {
		t.Fatalf("%d MCP sessions after shutdown", n)
	}
	if _, ok := h.app.Sessions.Client(tenant); ok {
		t.Fatal("sessions still running after shutdown")
	}
	if _, err := http.Get(url); err == nil {
		t.Fatal("server still accepts requests")
	}
}
