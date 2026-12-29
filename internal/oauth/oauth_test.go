package oauth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/login"
	"github.com/LeoFalco/readmark/internal/login/logintest"
	"github.com/LeoFalco/readmark/internal/oauth"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"golang.org/x/oauth2"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

const redirectURI = "http://127.0.0.1:33418/callback"

type env struct {
	t      *testing.T
	base   string
	as     *oauth.Server
	c      *http.Client
	client string // registered client_id
}

func newEnv(t *testing.T) *env {
	d := dbtest.Open(t)
	d.Reset(t)
	fake := logintest.NewFake(t)
	fake.SetUser(login.Identity{ProviderUserID: uuid.NewString(), Email: "owner@example.com"})

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	sessions, err := login.New(login.Config{
		Pool:       d.App,
		BaseURL:    srv.URL,
		SessionKey: bytes.Repeat([]byte{7}, 32),
		Providers:  []login.Provider{fake.Provider()},
	})
	if err != nil {
		t.Fatal(err)
	}
	as, err := oauth.New(oauth.Config{Pool: d.App, BaseURL: srv.URL, Sessions: sessions})
	if err != nil {
		t.Fatal(err)
	}
	sessions.Register(mux)
	as.Register(mux)
	// A stand-in for the MCP endpoint: it echoes the verified token.
	mux.Handle("/mcp", as.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(auth.TokenInfoFromContext(r.Context()))
	})))
	return &env{t: t, base: srv.URL, as: as, c: logintest.NoRedirectClient(t)}
}

func (e *env) do(req *http.Request) (*http.Response, []byte) {
	e.t.Helper()
	resp, err := e.c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (e *env) get(path string) (*http.Response, []byte) {
	req, _ := http.NewRequest(http.MethodGet, e.abs(path), nil)
	return e.do(req)
}

func (e *env) postForm(path string, v url.Values) (*http.Response, []byte) {
	req, _ := http.NewRequest(http.MethodPost, e.abs(path), strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return e.do(req)
}

func (e *env) abs(p string) string {
	if strings.HasPrefix(p, "http") {
		return p
	}
	return e.base + p
}

// callMCP calls the protected handler with token and returns the status and the TokenInfo.
func (e *env) callMCP(token string) (int, *auth.TokenInfo) {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.base+"/mcp", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, body := e.do(req)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, nil
	}
	var info auth.TokenInfo
	if err := json.Unmarshal(body, &info); err != nil {
		e.t.Fatalf("decode token info: %v", err)
	}
	return resp.StatusCode, &info
}

func (e *env) register(redirects ...string) (int, map[string]any) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{
		"client_name":                "Claude Code",
		"redirect_uris":              redirects,
		"token_endpoint_auth_method": "none",
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	})
	req, _ := http.NewRequest(http.MethodPost, e.base+"/register", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, body := e.do(req)
	var out map[string]any
	json.Unmarshal(body, &out)
	return resp.StatusCode, out
}

func (e *env) authorizeURL(challenge, state, redirect string) string {
	v := url.Values{
		"response_type":         {"code"},
		"client_id":             {e.client},
		"redirect_uri":          {redirect},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"scope":                 {"wa:read wa:send"},
		"resource":              {e.base + "/mcp"},
	}
	return "/authorize?" + v.Encode()
}

var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// consent opens the consent page (logging in first if needed) and posts it. It returns the
// redirect back to the client.
func (e *env) consent(verifier string, send bool) *url.URL {
	e.t.Helper()
	authz := e.authorizeURL(oauth2.S256ChallengeFromVerifier(verifier), "st-123", redirectURI)
	resp, body := e.get(authz)
	if resp.StatusCode == http.StatusFound {
		loc := resp.Header.Get("Location")
		if !strings.HasPrefix(loc, "/login?") {
			e.t.Fatalf("unauthenticated authorize redirected to %q", loc)
		}
		ret, _ := url.Parse(loc)
		start := "/login/fake?return=" + url.QueryEscape(ret.Query().Get("return"))
		if got := logintest.Login(e.t, e.c, e.base, start); got != authz {
			e.t.Fatalf("login returned to %q, want %q", got, authz)
		}
		resp, body = e.get(authz)
	}
	if resp.StatusCode != http.StatusOK {
		e.t.Fatalf("consent page: %d %s", resp.StatusCode, body)
	}
	page := string(body)
	if !strings.Contains(page, "Claude Code") {
		e.t.Fatal("consent page does not name the client")
	}
	if !strings.Contains(page, `<input type="checkbox" name="send">`) {
		e.t.Fatal("send checkbox missing or checked by default")
	}
	m := csrfRE.FindStringSubmatch(page)
	if m == nil {
		e.t.Fatal("no CSRF token on the consent page")
	}
	form := url.Values{
		"csrf":                  {m[1]},
		"client_id":             {e.client},
		"redirect_uri":          {redirectURI},
		"response_type":         {"code"},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {"st-123"},
		"scope":                 {"wa:read wa:send"},
		"resource":              {e.base + "/mcp"},
		"action":                {"allow"},
	}
	if send {
		form.Set("send", "on")
	}
	resp, body = e.postForm("/authorize", form)
	if resp.StatusCode != http.StatusFound {
		e.t.Fatalf("consent post: %d %s", resp.StatusCode, body)
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if !strings.HasPrefix(loc.String(), redirectURI+"?") || loc.Query().Get("state") != "st-123" {
		e.t.Fatalf("consent redirected to %q", loc)
	}
	return loc
}

func (e *env) code(verifier string, send bool) string {
	e.t.Helper()
	code := e.consent(verifier, send).Query().Get("code")
	if code == "" {
		e.t.Fatal("no code in the redirect")
	}
	return code
}

type tokens struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
	Error        string `json:"error"`
}

func (e *env) exchange(code, verifier string) (int, tokens) {
	e.t.Helper()
	resp, body := e.postForm("/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {e.client},
		"code_verifier": {verifier},
		"resource":      {e.base + "/mcp"},
	})
	var tk tokens
	json.Unmarshal(body, &tk)
	return resp.StatusCode, tk
}

func (e *env) refresh(rt string) (int, tokens) {
	return e.refreshWithScope(rt, "")
}

func (e *env) refreshWithScope(rt, scope string) (int, tokens) {
	e.t.Helper()
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rt},
		"client_id":     {e.client},
	}
	if scope != "" {
		form.Set("scope", scope)
	}
	resp, body := e.postForm("/token", form)
	var tk tokens
	json.Unmarshal(body, &tk)
	return resp.StatusCode, tk
}

func TestEndToEnd(t *testing.T) {
	e := newEnv(t)

	// 1. Without a token the resource answers 401 pointing at its metadata.
	resp, _ := e.get("/mcp")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %d", resp.StatusCode)
	}
	wantPRM := e.base + "/.well-known/oauth-protected-resource/mcp"
	if h := resp.Header.Get("WWW-Authenticate"); !strings.Contains(h, `resource_metadata="`+wantPRM+`"`) {
		t.Fatalf("WWW-Authenticate = %q", h)
	}

	// 2. Discovery.
	for _, p := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		resp, body := e.get(p)
		var prm struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
			ScopesSupported      []string `json:"scopes_supported"`
		}
		json.Unmarshal(body, &prm)
		if resp.StatusCode != 200 || prm.Resource != e.base+"/mcp" || !slices.Equal(prm.AuthorizationServers, []string{e.base}) ||
			!slices.Equal(prm.ScopesSupported, []string{"wa:read", "wa:send"}) {
			t.Fatalf("%s: %d %s", p, resp.StatusCode, body)
		}
	}
	resp, body := e.get("/.well-known/oauth-authorization-server")
	var asm map[string]any
	json.Unmarshal(body, &asm)
	if resp.StatusCode != 200 || asm["issuer"] != e.base || asm["token_endpoint"] != e.base+"/token" ||
		asm["registration_endpoint"] != e.base+"/register" || asm["revocation_endpoint"] != e.base+"/revoke" ||
		asm["authorization_endpoint"] != e.base+"/authorize" {
		t.Fatalf("server metadata: %s", body)
	}
	if !strings.Contains(string(body), `"code_challenge_methods_supported":["S256"]`) ||
		!strings.Contains(string(body), `"token_endpoint_auth_methods_supported":["none"]`) {
		t.Fatalf("server metadata: %s", body)
	}

	// 3. Dynamic client registration.
	status, reg := e.register("http://127.0.0.1/callback", "https://claude.ai/api/mcp/auth_callback")
	if status != http.StatusCreated || reg["client_id"] == "" || reg["token_endpoint_auth_method"] != "none" {
		t.Fatalf("register: %d %v", status, reg)
	}
	e.client = reg["client_id"].(string)

	// 4. Login and consent without the send checkbox; a wrong verifier fails and burns the code.
	verifier := oauth2.GenerateVerifier()
	code := e.code(verifier, false)
	if status, tk := e.exchange(code, oauth2.GenerateVerifier()); status != http.StatusBadRequest || tk.Error != "invalid_grant" {
		t.Fatalf("wrong verifier: %d %+v", status, tk)
	}
	if status, _ := e.exchange(code, verifier); status != http.StatusBadRequest {
		t.Fatalf("code reused after a failed attempt: %d", status)
	}

	// 5. A new code with the right verifier gives read-only tokens.
	verifier = oauth2.GenerateVerifier()
	code = e.code(verifier, false)
	status, tk := e.exchange(code, verifier)
	if status != http.StatusOK || tk.TokenType != "Bearer" || tk.ExpiresIn != 3600 || tk.Scope != "wa:read" || tk.RefreshToken == "" {
		t.Fatalf("exchange: %d %+v", status, tk)
	}
	status, info := e.callMCP(tk.AccessToken)
	if status != http.StatusOK || !slices.Equal(info.Scopes, []string{"wa:read"}) {
		t.Fatalf("mcp with token: %d %+v", status, info)
	}
	tenant, err := uuid.Parse(info.Extra["tenant_id"].(string))
	if err != nil || tenant == uuid.Nil {
		t.Fatalf("tenant_id = %v", info.Extra["tenant_id"])
	}

	// 6. Replaying the code fails and revokes the tokens issued from it.
	if status, tk := e.exchange(code, verifier); status != http.StatusBadRequest || tk.Error != "invalid_grant" {
		t.Fatalf("code replay: %d %+v", status, tk)
	}
	if status, _ := e.callMCP(tk.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("token of a replayed code still works: %d", status)
	}
	if status, _ := e.refresh(tk.RefreshToken); status != http.StatusBadRequest {
		t.Fatalf("refresh of a replayed code still works: %d", status)
	}

	// 7. With the checkbox: read and send. Refresh rotates; reusing the old refresh token revokes
	// the family.
	verifier = oauth2.GenerateVerifier()
	_, tk1 := e.exchange(e.code(verifier, true), verifier)
	if tk1.Scope != "wa:read wa:send" {
		t.Fatalf("scope with send = %q", tk1.Scope)
	}
	status, tk2 := e.refresh(tk1.RefreshToken)
	if status != http.StatusOK || tk2.AccessToken == tk1.AccessToken || tk2.RefreshToken == tk1.RefreshToken || tk2.Scope != "wa:read wa:send" {
		t.Fatalf("refresh: %d %+v", status, tk2)
	}
	if status, info := e.callMCP(tk2.AccessToken); status != http.StatusOK || !slices.Contains(info.Scopes, "wa:send") {
		t.Fatalf("refreshed token: %d", status)
	}
	grants, err := e.as.ListGrants(context.Background(), tenant)
	if err != nil || len(grants) != 1 || grants[0].ClientName != "Claude Code" {
		t.Fatalf("grants = %+v, %v", grants, err)
	}
	if status, tk := e.refresh(tk1.RefreshToken); status != http.StatusBadRequest || tk.Error != "invalid_grant" {
		t.Fatalf("old refresh token reuse: %d %+v", status, tk)
	}
	if status, _ := e.callMCP(tk2.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("family not revoked after refresh reuse: %d", status)
	}
	if status, _ := e.refresh(tk2.RefreshToken); status != http.StatusBadRequest {
		t.Fatalf("new refresh token survived family revocation: %d", status)
	}

	// 8. /revoke.
	verifier = oauth2.GenerateVerifier()
	_, tk3 := e.exchange(e.code(verifier, false), verifier)
	if status, _ := e.callMCP(tk3.AccessToken); status != http.StatusOK {
		t.Fatalf("fresh token: %d", status)
	}
	resp, _ = e.postForm("/revoke", url.Values{"token": {tk3.RefreshToken}, "client_id": {e.client}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if status, _ := e.callMCP(tk3.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("access token after revoke: %d", status)
	}

	// 9. Grants from the panel: list and revoke.
	verifier = oauth2.GenerateVerifier()
	_, tk4 := e.exchange(e.code(verifier, false), verifier)
	grants, _ = e.as.ListGrants(context.Background(), tenant)
	if len(grants) != 1 {
		t.Fatalf("grants = %+v", grants)
	}
	if err := e.as.RevokeGrant(context.Background(), uuid.New(), grants[0].ID); err != oauth.ErrNotFound {
		t.Fatalf("revoke another tenant's grant: %v", err)
	}
	if err := e.as.RevokeGrant(context.Background(), tenant, grants[0].ID); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.callMCP(tk4.AccessToken); status != http.StatusUnauthorized {
		t.Fatalf("access token after grant revoke: %d", status)
	}

	// 10. Personal API tokens work with the same middleware.
	at, plain, err := e.as.CreateAPIToken(context.Background(), tenant, uuid.Nil, "script", []string{"wa:send"})
	if err != nil {
		t.Fatal(err)
	}
	status, info = e.callMCP(plain)
	if status != http.StatusOK || info.Extra["tenant_id"] != tenant.String() || !slices.Equal(info.Scopes, []string{"wa:read", "wa:send"}) {
		t.Fatalf("api token: %d %+v", status, info)
	}
	list, _ := e.as.ListAPITokens(context.Background(), tenant)
	if len(list) != 1 || list[0].LastUsedAt == nil {
		t.Fatalf("api tokens = %+v", list)
	}
	if err := e.as.RevokeAPIToken(context.Background(), tenant, at.ID); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.callMCP(plain); status != http.StatusUnauthorized {
		t.Fatalf("revoked api token: %d", status)
	}
	// A personal API token created before the rename to Readmark keeps working.
	legacy := sha256.Sum256([]byte("hub_pat_old"))
	if _, err := dbtest.Open(t).Admin.Exec(context.Background(),
		"INSERT INTO api_tokens (hash, tenant_id, name, scopes) VALUES ($1, $2, 'old', '{wa:read}')", legacy[:], tenant); err != nil {
		t.Fatal(err)
	}
	if status, _ := e.callMCP("hub_pat_old"); status != http.StatusOK {
		t.Fatalf("legacy api token: %d", status)
	}
	if status, _ := e.callMCP("readmark_at_garbage"); status != http.StatusUnauthorized {
		t.Fatalf("garbage token: %d", status)
	}
}

func TestRefreshCanOnlyReduceScopes(t *testing.T) {
	e := newEnv(t)
	if status, out := e.register(redirectURI); status != http.StatusCreated {
		t.Fatalf("register: %d %v", status, out)
	} else {
		e.client = out["client_id"].(string)
	}

	verifier := oauth2.GenerateVerifier()
	status, original := e.exchange(e.code(verifier, true), verifier)
	if status != http.StatusOK || original.Scope != "wa:read wa:send" {
		t.Fatalf("initial exchange: %d %+v", status, original)
	}

	status, narrowed := e.refreshWithScope(original.RefreshToken, "wa:read")
	if status != http.StatusOK || narrowed.Scope != "wa:read" {
		t.Fatalf("narrowed refresh: %d %+v", status, narrowed)
	}
	if status, info := e.callMCP(narrowed.AccessToken); status != http.StatusOK ||
		!slices.Equal(info.Scopes, []string{"wa:read"}) {
		t.Fatalf("narrowed access token: %d %+v", status, info)
	}

	if status, tk := e.refreshWithScope(narrowed.RefreshToken, "wa:read wa:send"); status != http.StatusBadRequest ||
		tk.Error != "invalid_scope" {
		t.Fatalf("scope expansion: %d %+v", status, tk)
	}
	if status, tk := e.refresh(narrowed.RefreshToken); status != http.StatusOK || tk.Scope != "wa:read" {
		t.Fatalf("refresh after rejected expansion: %d %+v", status, tk)
	}
}

func TestRegisterValidation(t *testing.T) {
	e := newEnv(t)
	for _, bad := range [][]string{
		{},
		{"http://example.com/cb"},
		{"ftp://example.com/cb"},
		{"https://example.com/cb#frag"},
		{"/relative"},
		{"https://user:pw@example.com/cb"},
		{"https://example.com/" + strings.Repeat("a", 1200)},
		slices.Repeat([]string{"https://example.com/cb"}, 11),
	} {
		if status, out := e.register(bad...); status != http.StatusBadRequest {
			t.Errorf("register %v: %d %v", bad, status, out)
		}
	}
	for _, good := range []string{"http://localhost/cb", "http://127.0.0.1:8080/cb", "http://[::1]/cb", "https://claude.ai/api/mcp/auth_callback"} {
		if status, out := e.register(good); status != http.StatusCreated {
			t.Errorf("register %s: %d %v", good, status, out)
		}
	}
}

func TestAuthorizeValidation(t *testing.T) {
	e := newEnv(t)
	_, reg := e.register("http://127.0.0.1/callback")
	e.client = reg["client_id"].(string)
	cv := oauth2.GenerateVerifier()
	challenge := oauth2.S256ChallengeFromVerifier(cv)

	// A loopback redirect URI may use any port; a different path or host may not (and is not
	// redirected to).
	resp, _ := e.get(e.authorizeURL(challenge, "s", "http://127.0.0.1:5555/callback"))
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/login?") {
		t.Fatalf("loopback with port: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	for _, bad := range []string{"http://127.0.0.1:5555/other", "http://localhost/callback", "https://evil.example/callback"} {
		resp, _ := e.get(e.authorizeURL(challenge, "s", bad))
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("redirect_uri %s: %d", bad, resp.StatusCode)
		}
	}

	// Errors after the redirect URI is known go back to the client.
	u := e.authorizeURL("", "s", redirectURI)
	resp, _ = e.get(u)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || loc.Query().Get("error") != "invalid_request" || loc.Query().Get("state") != "s" {
		t.Fatalf("missing PKCE: %d %s", resp.StatusCode, loc)
	}
	v := url.Values{"response_type": {"code"}, "client_id": {e.client}, "redirect_uri": {redirectURI},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "resource": {"https://other.example/mcp"}}
	resp, _ = e.get("/authorize?" + v.Encode())
	loc, _ = url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("error") != "invalid_target" {
		t.Fatalf("wrong resource: %s", loc)
	}
	v.Set("resource", e.base+"/mcp")
	v.Set("code_challenge_method", "plain")
	resp, _ = e.get("/authorize?" + v.Encode())
	loc, _ = url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("error") != "invalid_request" {
		t.Fatalf("plain PKCE: %s", loc)
	}

	// Consent post without a valid CSRF token is refused, and denial redirects access_denied.
	verifier := oauth2.GenerateVerifier()
	e.consent(verifier, false) // logs in
	form := url.Values{"client_id": {e.client}, "redirect_uri": {redirectURI}, "response_type": {"code"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "action": {"allow"}, "csrf": {"forged"}}
	resp, _ = e.postForm("/authorize", form)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("forged CSRF: %d", resp.StatusCode)
	}
	// A client asking only for wa:read is not offered wa:send, even if the form says so.
	ro := url.Values{"response_type": {"code"}, "client_id": {e.client}, "redirect_uri": {redirectURI},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "scope": {"wa:read"}}
	_, page := e.get("/authorize?" + ro.Encode())
	if strings.Contains(string(page), `name="send"`) {
		t.Fatal("send checkbox offered to a read-only request")
	}
	ro.Set("csrf", csrfRE.FindStringSubmatch(string(page))[1])
	ro.Set("action", "allow")
	ro.Set("send", "on")
	resp, _ = e.postForm("/authorize", ro)
	loc, _ = url.Parse(resp.Header.Get("Location"))
	if _, tk := e.exchange(loc.Query().Get("code"), cv); tk.Scope != "wa:read" {
		t.Fatalf("read-only request granted %+v", tk)
	}

	_, page = e.get(e.authorizeURL(challenge, "s", redirectURI))
	form.Set("csrf", csrfRE.FindStringSubmatch(string(page))[1])
	form.Set("action", "deny")
	resp, _ = e.postForm("/authorize", form)
	loc, _ = url.Parse(resp.Header.Get("Location"))
	if loc.Query().Get("error") != "access_denied" {
		t.Fatalf("deny: %s", loc)
	}
}

func TestCleanupDeletesUnusedClients(t *testing.T) {
	e := newEnv(t)
	d := dbtest.Open(t)
	ctx := context.Background()
	_, unused := e.register(redirectURI)
	_, used := e.register(redirectURI)
	e.client = used["client_id"].(string)
	verifier := strings.Repeat("v", 43)
	if status, _ := e.exchange(e.code(verifier, false), verifier); status != http.StatusOK {
		t.Fatalf("exchange: %d", status)
	}
	if _, err := d.Admin.Exec(ctx, "UPDATE oauth_clients SET created_at = now() - interval '2 days'"); err != nil {
		t.Fatal(err)
	}
	_, fresh := e.register(redirectURI)
	if err := e.as.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	exists := func(id any) bool {
		var ok bool
		d.Admin.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM oauth_clients WHERE client_id = $1)", id).Scan(&ok)
		return ok
	}
	if exists(unused["client_id"]) || !exists(used["client_id"]) || !exists(fresh["client_id"]) {
		t.Fatalf("after cleanup: unused %t, used %t, fresh %t",
			exists(unused["client_id"]), exists(used["client_id"]), exists(fresh["client_id"]))
	}
}

func TestCodeExchangeChecksTheResource(t *testing.T) {
	e := newEnv(t)
	d := dbtest.Open(t)
	_, reg := e.register(redirectURI)
	e.client = reg["client_id"].(string)
	verifier := strings.Repeat("w", 43)
	code := e.code(verifier, false)
	// Only the service's own resource passes /authorize; pretend the code named another one.
	if _, err := d.Admin.Exec(context.Background(), "UPDATE oauth_codes SET resource = 'https://other.example/mcp'"); err != nil {
		t.Fatal(err)
	}
	if status, tk := e.exchange(code, verifier); status != http.StatusBadRequest || tk.Error != "invalid_target" {
		t.Fatalf("exchange with another resource: %d %+v", status, tk)
	}
}

func TestRegisterRateLimitHook(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	sessions, err := login.New(login.Config{Pool: d.App, BaseURL: "http://readmark.test", SessionKey: bytes.Repeat([]byte{7}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	as, err := oauth.New(oauth.Config{Pool: d.App, BaseURL: "http://readmark.test", Sessions: sessions,
		AllowRegister: func(*http.Request) (bool, time.Duration) { n++; return n <= 1, time.Minute }})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	as.Register(mux)
	body := `{"client_name":"x","redirect_uris":["` + redirectURI + `"]}`
	for i, want := range []int{http.StatusCreated, http.StatusTooManyRequests} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("registration %d: %d %s", i+1, rec.Code, rec.Body)
		}
	}
}
