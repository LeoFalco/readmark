package app_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/app"
	"github.com/LeoFalco/readmark/internal/bridge/bridgetest"
	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/login"
	"github.com/LeoFalco/readmark/internal/login/logintest"
	"github.com/LeoFalco/readmark/internal/sessions"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

const (
	ownPhone   = "5511000000000"
	pairCode   = "ABCD-EFGH"
	deviceJID  = ownPhone + ":3@s.whatsapp.net"
	aliceJID   = "5511999990001@s.whatsapp.net"
	secretChat = "5511888880000@s.whatsapp.net"
)

// waClient is the fake WhatsApp client the app's sessions manager runs: bridgetest.Fake for the
// bridge calls, plus the pairing behaviour (Connect emits the QR event a fresh connection sends,
// PairPhone returns pairCode).
type waClient struct {
	*bridgetest.Fake
	mu       sync.Mutex
	paired   bool
	handlers []whatsmeow.EventHandler
}

func (c *waClient) AddEventHandler(h whatsmeow.EventHandler) uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handlers = append(c.handlers, h)
	return uint32(len(c.handlers))
}

func (c *waClient) Connect() error {
	c.mu.Lock()
	paired, hs := c.paired, append([]whatsmeow.EventHandler(nil), c.handlers...)
	c.mu.Unlock()
	if !paired {
		for _, h := range hs {
			h(&events.QR{Codes: []string{"qr"}})
		}
	}
	return nil
}

func (c *waClient) PairPhone(context.Context, string, bool, whatsmeow.PairClientType, string) (string, error) {
	return pairCode, nil
}

func (c *waClient) DeviceID() *types.JID {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.paired {
		return nil
	}
	return c.Fake.DeviceID()
}

// factory hands out waClients and remembers the last paired one.
type factory struct {
	mu   sync.Mutex
	last *waClient
}

func (f *factory) NewClient(_ context.Context, device *types.JID) (sessions.Client, error) {
	c := &waClient{Fake: bridgetest.NewFake(ownPhone), paired: device != nil}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last = c
	return c, nil
}

func (f *factory) DeleteDevice(context.Context, types.JID) error { return nil }

func (f *factory) client() *waClient {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

// harness is the real app router on an httptest server, with the fake login provider, the fake
// WhatsApp factory and the test Postgres (as the RLS-bound role).
type harness struct {
	t       *testing.T
	ctx     context.Context
	d       *dbtest.DB
	app     *app.App
	srv     *httptest.Server
	base    string
	login   *logintest.Fake
	factory *factory
	c       *http.Client
}

func testConfig(base string) app.Config {
	return app.Config{
		BaseURL:           base,
		SessionKey:        bytes.Repeat([]byte{9}, 32),
		MaxTenants:        5,
		MaxAccounts:       50,
		Retention:         7 * 24 * time.Hour,
		RequestsPerMinute: 60,
		SendsPerDay:       200,
		RegistersPerHour:  10,
	}
}

func newHarness(t *testing.T, change func(*app.Config)) *harness {
	return newHarnessOn(t, nil, change)
}

func newHarnessOn(t *testing.T, pool *pgxpool.Pool, change func(*app.Config)) *harness {
	t.Helper()
	d := dbtest.Open(t)
	d.Reset(t)
	if pool == nil {
		pool = d.App
	}
	h := &harness{t: t, ctx: context.Background(), d: d, login: logintest.NewFake(t), factory: &factory{}}
	var handler http.Handler = http.NotFoundHandler()
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler.ServeHTTP(w, r) }))
	t.Cleanup(h.srv.Close)
	h.base = h.srv.URL

	cfg := testConfig(h.base)
	if change != nil {
		change(&cfg)
	}
	a, err := app.New(cfg, pool, app.Options{
		Factory:         h.factory,
		Providers:       []login.Provider{h.login.Provider()},
		MCPPollInterval: 10 * time.Millisecond,
		Log:             slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Sessions.Close)
	h.app = a
	handler = a.Handler
	h.c = logintest.NoRedirectClient(t)
	return h
}

// signIn logs h.c in as a new account and returns its tenant.
func (h *harness) signIn(subject string) uuid.UUID {
	h.t.Helper()
	h.login.SetUser(login.Identity{ProviderUserID: subject, Email: subject + "@example.com", Name: "Name of " + subject,
		AvatarURL: "https://avatars.githubusercontent.com/u/1"})
	logintest.Login(h.t, h.c, h.base, "/login/fake?return=%2Fdashboard")
	return h.tenantOf(subject)
}

func (h *harness) tenantOf(subject string) uuid.UUID {
	h.t.Helper()
	var id uuid.UUID
	if err := h.d.Admin.QueryRow(h.ctx, "SELECT tenant_id FROM identities WHERE provider_user_id = $1", subject).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// pairDirectly stores a paired device for tenant and starts its session, as after a restart.
func (h *harness) pairDirectly(tenant uuid.UUID) *waClient {
	h.t.Helper()
	if _, err := h.d.Admin.Exec(h.ctx, "UPDATE tenants SET device_jid = $2, status = 'connected', paired_at = now() WHERE id = $1",
		tenant, deviceJID); err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.app.Sessions.StartAll(h.ctx); err != nil {
		h.t.Fatal(err)
	}
	return h.factory.client()
}

func (h *harness) do(req *http.Request) (*http.Response, string) {
	h.t.Helper()
	resp, err := h.c.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (h *harness) abs(p string) string {
	if strings.HasPrefix(p, "http") {
		return p
	}
	return h.base + p
}

func (h *harness) get(path string) (*http.Response, string) {
	req, _ := http.NewRequest(http.MethodGet, h.abs(path), nil)
	return h.do(req)
}

func (h *harness) postForm(path string, v url.Values) (*http.Response, string) {
	req, _ := http.NewRequest(http.MethodPost, h.abs(path), strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return h.do(req)
}

// bearer sends requests with a bearer token and no cookies.
func (h *harness) bearer(method, path, token, body string) (*http.Response, string) {
	h.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, h.abs(path), rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func csrfOf(t *testing.T, page string) string {
	t.Helper()
	m := csrfRE.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no CSRF token in page:\n%s", page)
	}
	return m[1]
}

type bearerTransport struct {
	token string
	next  http.RoundTripper
}

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

func loginIdentity(subject string) login.Identity {
	return login.Identity{ProviderUserID: subject, Email: subject + "@example.com"}
}

// newTenantWithChat creates another tenant with one chat and message.
func newTenantWithChat(t *testing.T, h *harness, chat, name, content string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := h.d.Admin.QueryRow(h.ctx, "INSERT INTO tenants DEFAULT VALUES RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := h.app.Store.StoreChat(h.ctx, id, store.Chat{JID: chat, Name: name, LastMessageTime: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := h.app.Store.StoreMessage(h.ctx, id, store.Message{ID: "x-" + name, ChatJID: chat, Sender: "5511888880000",
		Content: content, Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return id
}
