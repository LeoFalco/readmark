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

	"github.com/LeoFalco/hub/internal/app"
	"github.com/LeoFalco/hub/internal/db"
	"github.com/LeoFalco/hub/internal/db/dbtest"
	"github.com/LeoFalco/hub/internal/oauth"
	"github.com/LeoFalco/hub/internal/store"
	"github.com/google/uuid"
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
}

// apiToken creates a personal API token for a new signed-in tenant.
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
	if resp, _ := h.bearer(http.MethodGet, "/v1/chats", "hub_pat_nope", ""); resp.StatusCode != http.StatusUnauthorized {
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
		"HUB_DATABASE_URL": "postgres://u:p@h/db",
		"HUB_BASE_URL":     "https://hub.example/",
		"HUB_SESSION_KEY":  strings.Repeat("k", 32),
	}
	c, err := app.ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.DeviceDatabaseURL != c.DatabaseURL || c.BaseURL != "https://hub.example" || c.MaxTenants != 20 ||
		c.Retention != 168*time.Hour || c.Addr != ":8080" || c.RequestsPerMinute != 60 || c.SendsPerDay != 200 ||
		c.RegistersPerHour != 10 || c.AllowRLSBypass || c.TrustProxy {
		t.Fatalf("defaults: %+v", c)
	}
	env["HUB_RETENTION"] = "10m"
	env["HUB_GITHUB_CLIENT_ID"] = "only-id"
	delete(env, "HUB_SESSION_KEY")
	_, err = app.ConfigFromEnv(func(k string) string { return env[k] })
	for _, want := range []string{"HUB_RETENTION", "HUB_GITHUB_CLIENT_SECRET", "HUB_SESSION_KEY"} {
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
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
	if _, ok := h.app.Sessions.Client(tenant); ok {
		t.Fatal("sessions still running after shutdown")
	}
	if _, err := http.Get(url); err == nil {
		t.Fatal("server still accepts requests")
	}
}
