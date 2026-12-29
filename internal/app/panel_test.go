package app_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/LeoFalco/readmark/internal/app"
	"github.com/LeoFalco/readmark/internal/oauth"
)

func TestPanelSmoke(t *testing.T) {
	h := newHarness(t, nil)

	// Logged out: the landing page, and the dashboard sends to the login.
	resp, page := h.get("/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, "not affiliated with") || !strings.Contains(page, `href="/login/fake?return=%2Fdashboard"`) {
		t.Fatalf("landing: %d\n%s", resp.StatusCode, page)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatalf("CSP %q", resp.Header.Get("Content-Security-Policy"))
	}
	if strings.Contains(page, "sentry") {
		t.Fatal("the page loads Sentry without a DSN")
	}
	resp, _ = h.get("/dashboard")
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login?return=") {
		t.Fatalf("dashboard without login: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, p := range []string{"/static/hx.js", "/static/style.css"} {
		if resp, _ := h.get(p); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", p, resp.StatusCode)
		}
	}

	tenant := h.signIn("panel-user")
	resp, page = h.get("/dashboard")
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, "Not paired") || !strings.Contains(page, `action="/dashboard/pair"`) ||
		!strings.Contains(page, "Name of panel-user") || !strings.Contains(page, `src="https://avatars.githubusercontent.com/u/1"`) {
		t.Fatalf("dashboard: %d\n%s", resp.StatusCode, page)
	}
	csrf := csrfOf(t, page)

	// A post without the CSRF token is refused and pairs nothing.
	resp, _ = h.postForm("/dashboard/pair", url.Values{"phone": {"5511987654321"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("pair without CSRF: %d", resp.StatusCode)
	}
	resp, _ = h.postForm("/dashboard/pair", url.Values{"phone": {"5511987654321"}, "csrf": {"forged"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("pair with a wrong CSRF: %d", resp.StatusCode)
	}

	resp, page = h.postForm("/dashboard/pair", url.Values{"phone": {"+55 11 98765-4321"}, "csrf": {csrf}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, pairCode) || !strings.Contains(page, "Linked devices") {
		t.Fatalf("pair: %d\n%s", resp.StatusCode, page)
	}
	resp, frag := h.get("/dashboard/status")
	if resp.StatusCode != http.StatusOK || !strings.Contains(frag, "Waiting for the code") || strings.Contains(frag, "<html") {
		t.Fatalf("status fragment: %d\n%s", resp.StatusCode, frag)
	}
	if !strings.Contains(frag, "*4321") || strings.Contains(frag, "98765") {
		t.Fatalf("status fragment shows the number unmasked:\n%s", frag)
	}

	// Pairing by QR replaces the pairing by code and shows the code to scan in the status.
	resp, _ = h.postForm("/dashboard/pair-qr", url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("pair by QR: %d", resp.StatusCode)
	}
	_, frag = h.get("/dashboard/status")
	if !strings.Contains(frag, "Waiting for the scan") || !strings.Contains(frag, `<svg class="qr"`) {
		t.Fatalf("status fragment without the QR code:\n%s", frag)
	}
	if _, page = h.get("/dashboard"); strings.Contains(page, `id="phone"`) {
		t.Fatalf("dashboard offers the phone form next to the QR code")
	}

	// Unpair puts the tenant back to a state that can pair.
	resp, _ = h.postForm("/dashboard/unpair", url.Values{"csrf": {csrf}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("unpair: %d", resp.StatusCode)
	}
	if st, _ := h.app.Sessions.State(h.ctx, tenant); st.Status != "logged_out" {
		t.Fatalf("status after unpair: %s", st.Status)
	}

	// API tokens: created once with its plaintext, listed, revoked.
	resp, page = h.postForm("/tokens", url.Values{"name": {"script"}, "csrf": {csrf}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, "readmark_pat_") || !strings.Contains(page, "shown only once") {
		t.Fatalf("create token: %d\n%s", resp.StatusCode, page)
	}
	if _, page = h.get("/tokens"); strings.Contains(page, "readmark_pat_") || !strings.Contains(page, "script") {
		t.Fatalf("token list shows the secret or misses the token:\n%s", page)
	}
	list, _ := h.app.OAuth.ListAPITokens(h.ctx, tenant)
	if len(list) != 1 || len(list[0].Scopes) != 1 || list[0].Scopes[0] != oauth.ScopeRead {
		t.Fatalf("tokens %+v", list)
	}
	if resp, _ = h.postForm("/tokens/"+list[0].ID.String()+"/revoke", url.Values{"csrf": {csrf}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if list, _ = h.app.OAuth.ListAPITokens(h.ctx, tenant); len(list) != 0 {
		t.Fatalf("token not revoked: %+v", list)
	}

	if resp, _ := h.get("/apps"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/connect" {
		t.Fatalf("/apps: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, p := range []string{"/connect", "/account"} {
		resp, page := h.get(p)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", p, resp.StatusCode)
		}
		if p == "/connect" && (!strings.Contains(page, "claude mcp add --transport http readmark "+h.base+"/mcp") ||
			!strings.Contains(page, "[mcp_servers.readmark]")) {
			t.Fatalf("connect page:\n%s", page)
		}
	}
}

func TestDeleteAccount(t *testing.T) {
	h := newHarness(t, nil)
	other := newTenantWithChat(t, h, secretChat, "Other", "keep me")
	tenant := h.signIn("leaving")
	h.pairDirectly(tenant)
	newTenantData := func() {
		if _, err := h.d.Admin.Exec(h.ctx, `INSERT INTO chats (tenant_id, jid, name) VALUES ($1, $2, 'A')`, tenant, aliceJID); err != nil {
			t.Fatal(err)
		}
	}
	newTenantData()
	_, page := h.get("/account")
	csrf := csrfOf(t, page)

	resp, _ := h.postForm("/account/delete", url.Values{"csrf": {csrf}, "confirm": {"nope"}})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("delete without the word: %d", resp.StatusCode)
	}
	resp, _ = h.postForm("/account/delete", url.Values{"confirm": {"delete"}})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("delete without CSRF: %d", resp.StatusCode)
	}
	resp, _ = h.postForm("/account/delete", url.Values{"csrf": {csrf}, "confirm": {"delete"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	var n int
	if err := h.d.Admin.QueryRow(h.ctx, `SELECT (SELECT count(*) FROM tenants WHERE id = $1) + (SELECT count(*) FROM chats WHERE tenant_id = $1)
		+ (SELECT count(*) FROM identities WHERE tenant_id = $1) + (SELECT count(*) FROM web_sessions WHERE tenant_id = $1)`, tenant).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d rows of the deleted tenant remain", n)
	}
	if _, ok := h.app.Sessions.Client(tenant); ok {
		t.Fatal("the deleted tenant's session still runs")
	}
	if err := h.d.Admin.QueryRow(h.ctx, "SELECT count(*) FROM chats WHERE tenant_id = $1", other).Scan(&n); err != nil || n != 1 {
		t.Fatal("another tenant's data was deleted")
	}
	// The browser session is gone with the account.
	if resp, _ := h.get("/dashboard"); resp.StatusCode != http.StatusFound {
		t.Fatalf("dashboard after delete: %d", resp.StatusCode)
	}
}

func TestLandingShowsWaitlistWhenFull(t *testing.T) {
	h := newHarness(t, func(c *app.Config) { c.MaxTenants = 1 })
	tenant := newTenantWithChat(t, h, secretChat, "x", "y")
	if _, err := h.d.Admin.Exec(h.ctx, "UPDATE tenants SET status = 'connected', device_jid = $2 WHERE id = $1", tenant, deviceJID); err != nil {
		t.Fatal(err)
	}
	if _, page := h.get("/"); !strings.Contains(page, "waitlist") {
		t.Fatalf("landing without the waitlist notice:\n%s", page)
	}
	h.signIn("waiting")
	_, page := h.get("/dashboard")
	resp, page := h.postForm("/dashboard/pair", url.Values{"phone": {"5511987654321"}, "csrf": {csrfOf(t, page)}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, "waitlist") {
		t.Fatalf("pair when full: %d\n%s", resp.StatusCode, page)
	}
}

func TestPanelLoadsSentryWithDSN(t *testing.T) {
	h := newHarness(t, func(c *app.Config) { c.SentryWebDSN, c.Release = "https://key@o1.ingest.us.sentry.io/2", "abc123" })
	resp, page := h.get("/")
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self' https://browser.sentry-cdn.com;") ||
		!strings.Contains(csp, "connect-src 'self' https://o1.ingest.us.sentry.io;") {
		t.Fatalf("CSP %q", csp)
	}
	if !strings.Contains(page, `data-dsn="https://key@o1.ingest.us.sentry.io/2" data-release="abc123"`) ||
		!strings.Contains(page, `integrity="sha384-`) {
		t.Fatalf("landing:\n%s", page)
	}
	if resp, _ := h.get("/static/sentry.js"); resp.StatusCode != http.StatusOK {
		t.Fatalf("sentry.js: %d", resp.StatusCode)
	}

	// Signed in, the browser is told which account it is, and the phone number stays out of replays.
	tenant := h.signIn("sentry-user")
	_, page = h.get("/dashboard")
	if !strings.Contains(page, `data-tenant="`+tenant.String()+`"`) {
		t.Fatalf("dashboard:\n%s", page)
	}
}
