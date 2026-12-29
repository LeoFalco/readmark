package login_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/login"
	"github.com/LeoFalco/readmark/internal/login/logintest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

type env struct {
	srv  *httptest.Server
	svc  *login.Service
	fake *logintest.Fake
	d    *dbtest.DB
}

func newEnv(t *testing.T, maxTenants int) *env {
	d := dbtest.Open(t)
	d.Reset(t)
	fake := logintest.NewFake(t)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	svc, err := login.New(login.Config{
		Pool:        d.App,
		BaseURL:     srv.URL,
		SessionKey:  []byte(strings.Repeat("k", 32)),
		Providers:   []login.Provider{fake.Provider()},
		MaxAccounts: maxTenants,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.Register(mux)
	mux.HandleFunc("GET /whoami", func(w http.ResponseWriter, r *http.Request) {
		u, ok := svc.CurrentUser(r)
		if !ok {
			http.Error(w, "anonymous", http.StatusUnauthorized)
			return
		}
		w.Write([]byte(u.TenantID.String() + " " + u.Email + " " + svc.CSRFToken(u)))
	})
	return &env{srv: srv, svc: svc, fake: fake, d: d}
}

func (e *env) whoami(t *testing.T, c *http.Client) (int, string) {
	t.Helper()
	resp, err := c.Get(e.srv.URL + "/whoami")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	b.Write(buf[:n])
	return resp.StatusCode, b.String()
}

func TestFirstLoginCreatesTenantAndLaterLoginsReuseIt(t *testing.T) {
	e := newEnv(t, 0)
	e.fake.SetUser(login.Identity{ProviderUserID: "42", Email: "a@example.com"})

	c1 := logintest.NoRedirectClient(t)
	if code, _ := e.whoami(t, c1); code != http.StatusUnauthorized {
		t.Fatalf("anonymous whoami: %d", code)
	}
	if got := logintest.Login(t, c1, e.srv.URL, "/login/fake?return=/whoami"); got != "/whoami" {
		t.Fatalf("return location %q", got)
	}
	code, body1 := e.whoami(t, c1)
	if code != http.StatusOK || !strings.Contains(body1, "a@example.com") {
		t.Fatalf("whoami after login: %d %q", code, body1)
	}

	c2 := logintest.NoRedirectClient(t)
	logintest.Login(t, c2, e.srv.URL, "/login/fake")
	_, body2 := e.whoami(t, c2)
	if strings.Fields(body1)[0] != strings.Fields(body2)[0] {
		t.Fatalf("second login got another tenant: %q vs %q", body1, body2)
	}

	e.fake.SetUser(login.Identity{ProviderUserID: "43"})
	c3 := logintest.NoRedirectClient(t)
	logintest.Login(t, c3, e.srv.URL, "/login/fake")
	_, body3 := e.whoami(t, c3)
	if strings.Fields(body1)[0] == strings.Fields(body3)[0] {
		t.Fatal("another account shares the tenant")
	}

	var tenants, users int
	ctx := context.Background()
	e.d.Admin.QueryRow(ctx, "SELECT count(*) FROM tenants").Scan(&tenants)
	e.d.Admin.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&users)
	if tenants != 2 || users != 2 {
		t.Fatalf("tenants=%d users=%d, want 2 and 2", tenants, users)
	}
}

func TestReturnMustBeLocal(t *testing.T) {
	e := newEnv(t, 0)
	e.fake.SetUser(login.Identity{ProviderUserID: "1"})
	c := logintest.NoRedirectClient(t)
	for _, ret := range []string{"https://evil.example/", "//evil.example/", "/\\evil.example",
		"/\t/evil.example", "/\n/evil.example", "/\r/evil.example", "/%09/x\t"} {
		if got := logintest.Login(t, c, e.srv.URL, "/login/fake?return="+url.QueryEscape(ret)); got != "/" {
			t.Fatalf("return %q redirected to %q", ret, got)
		}
	}
}

func TestCallbackRejectsWrongState(t *testing.T) {
	e := newEnv(t, 0)
	c := logintest.NoRedirectClient(t)
	resp, err := c.Get(e.srv.URL + "/login/fake")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp, err = c.Get(e.srv.URL + "/auth/callback/fake?code=x&state=forged")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("forged state: status %d", resp.StatusCode)
	}
	// Without the flow cookie at all.
	resp, err = http.Get(e.srv.URL + "/auth/callback/fake?code=x&state=y")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("no flow cookie: status %d", resp.StatusCode)
	}
}

func TestHTTPSCookiesUseTheHostPrefix(t *testing.T) {
	d := dbtest.Open(t)
	fake := logintest.NewFake(t)
	svc, err := login.New(login.Config{Pool: d.App, BaseURL: "https://readmark.example",
		SessionKey: []byte(strings.Repeat("k", 32)), Providers: []login.Provider{fake.Provider()}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://readmark.example/login/fake", nil))
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies %v", cookies)
	}
	if c := cookies[0]; c.Name != "__Host-readmark_login" || !c.Secure || c.Path != "/" || c.Domain != "" {
		t.Fatalf("flow cookie %+v", c)
	}
}

func TestSessionCookieWithAWrongSignatureIsIgnored(t *testing.T) {
	e := newEnv(t, 0)
	e.fake.SetUser(login.Identity{ProviderUserID: "9"})
	c := logintest.NoRedirectClient(t)
	logintest.Login(t, c, e.srv.URL, "/login/fake")
	u, _ := url.Parse(e.srv.URL)
	var session *http.Cookie
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == "readmark_session" {
			session = ck
		}
	}
	if session == nil {
		t.Fatal("no session cookie after login")
	}
	payload, sig, ok := strings.Cut(session.Value, ".")
	if !ok || sig == "" {
		t.Fatalf("session cookie %q is not payload.signature", session.Value)
	}
	whoami := func(value string) int {
		req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/whoami", nil)
		req.AddCookie(&http.Cookie{Name: "readmark_session", Value: value})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := whoami(session.Value); code != http.StatusOK {
		t.Fatalf("untouched cookie: status %d", code)
	}
	// The payload still names a live session, so only the signature check can refuse these.
	for _, forged := range []string{strings.Repeat("A", len(sig)), ""} {
		if code := whoami(payload + "." + forged); code != http.StatusUnauthorized {
			t.Fatalf("signature %q: status %d", forged, code)
		}
	}
}

func TestLogoutRevokesSession(t *testing.T) {
	e := newEnv(t, 0)
	e.fake.SetUser(login.Identity{ProviderUserID: "7"})
	c := logintest.NoRedirectClient(t)
	logintest.Login(t, c, e.srv.URL, "/login/fake")
	_, body := e.whoami(t, c)
	csrf := strings.Fields(body)[len(strings.Fields(body))-1]

	// Keep the cookie to replay it after logout.
	u, _ := url.Parse(e.srv.URL)
	old := c.Jar.Cookies(u)

	resp, err := c.PostForm(e.srv.URL+"/logout", url.Values{"csrf": {"wrong"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("logout without CSRF: %d", resp.StatusCode)
	}
	resp, err = c.PostForm(e.srv.URL+"/logout", url.Values{"csrf": {csrf}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	c.Jar.SetCookies(u, old)
	if code, _ := e.whoami(t, c); code != http.StatusUnauthorized {
		t.Fatalf("replayed session after logout: %d", code)
	}
}

func TestMaxTenants(t *testing.T) {
	e := newEnv(t, 1)
	e.fake.SetUser(login.Identity{ProviderUserID: "1"})
	logintest.Login(t, logintest.NoRedirectClient(t), e.srv.URL, "/login/fake")

	e.fake.SetUser(login.Identity{ProviderUserID: "2"})
	c := logintest.NoRedirectClient(t)
	resp, _ := c.Get(e.srv.URL + "/login/fake")
	resp.Body.Close()
	resp, _ = c.Get(resp.Header.Get("Location"))
	resp.Body.Close()
	resp, err := c.Get(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("second tenant over the cap: %d", resp.StatusCode)
	}

	// The existing account still signs in.
	e.fake.SetUser(login.Identity{ProviderUserID: "1"})
	logintest.Login(t, logintest.NoRedirectClient(t), e.srv.URL, "/login/fake")
}
