package app_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/login/logintest"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

const mcpRedirect = "http://127.0.0.1:33418/callback"

// TestEndToEndOAuthAndMCP drives the whole service the way Claude Code does: discovery, dynamic
// client registration, login, consent with PKCE, token, then MCP over Streamable HTTP with the
// access token, first read-only and then with wa:send.
func TestEndToEndOAuthAndMCP(t *testing.T) {
	h := newHarness(t, nil)

	// 1. Without a token, /mcp answers 401 pointing at the protected resource metadata.
	resp, _ := h.bearer(http.MethodPost, "/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /mcp without token: %d", resp.StatusCode)
	}
	prmURL := h.base + "/.well-known/oauth-protected-resource/mcp"
	if www := resp.Header.Get("WWW-Authenticate"); !strings.Contains(www, `resource_metadata="`+prmURL+`"`) {
		t.Fatalf("WWW-Authenticate = %q", www)
	}

	// 2. Discovery: protected resource metadata, then authorization server metadata.
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	getJSON(t, h, prmURL, &prm)
	if prm.Resource != h.base+"/mcp" || len(prm.AuthorizationServers) != 1 {
		t.Fatalf("protected resource metadata %+v", prm)
	}
	var asm struct {
		Issuer                string   `json:"issuer"`
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		RegistrationEndpoint  string   `json:"registration_endpoint"`
		CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	}
	getJSON(t, h, prm.AuthorizationServers[0]+"/.well-known/oauth-authorization-server", &asm)
	if asm.Issuer != h.base || !slices.Equal(asm.CodeChallengeMethods, []string{"S256"}) || asm.RegistrationEndpoint == "" {
		t.Fatalf("authorization server metadata %+v", asm)
	}

	// 3. Dynamic client registration.
	reg, _ := json.Marshal(map[string]any{"client_name": "Claude Code", "redirect_uris": []string{mcpRedirect},
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}})
	resp, body := h.bearer(http.MethodPost, asm.RegistrationEndpoint, "", string(reg))
	var client struct {
		ClientID string `json:"client_id"`
	}
	json.Unmarshal([]byte(body), &client)
	if resp.StatusCode != http.StatusCreated || client.ClientID == "" {
		t.Fatalf("register: %d %s", resp.StatusCode, body)
	}

	// Tenant B exists with data of its own; this test's user (tenant A) must never see it.
	other := newTenantWithChat(t, h, secretChat, "Secret of B", "b only")

	// 4-6. Authorize read-only (send unchecked), logging in on the way, and exchange the code.
	readToken := authorize(t, h, asm.AuthorizationEndpoint, asm.TokenEndpoint, client.ClientID, false)
	tenant := h.tenantOf("e2e-user")
	if tenant == other {
		t.Fatal("same tenant")
	}
	wa := h.pairDirectly(tenant)
	if err := h.app.Store.StoreChat(h.ctx, tenant, store.Chat{JID: aliceJID, Name: "Alice", LastMessageTime: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := h.app.Store.StoreMessage(h.ctx, tenant, store.Message{ID: "m1", ChatJID: aliceJID, Sender: "5511999990001",
		Content: "hello from alice", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}

	// 7. MCP with the read-only token: initialize, tools/list, a read tool, and a refused send.
	cs := connectMCP(t, h, readToken)
	tools, err := cs.ListTools(h.ctx, nil)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	if !slices.ContainsFunc(tools.Tools, func(tl *mcp.Tool) bool { return tl.Name == "send_message" }) {
		t.Fatal("tools/list has no send_message")
	}
	res, err := cs.CallTool(h.ctx, &mcp.CallToolParams{Name: "list_chats", Arguments: map[string]any{"limit": 50}})
	if err != nil || res.IsError {
		t.Fatalf("list_chats: %v %v", err, res)
	}
	chats := text(res)
	if !strings.Contains(chats, "Alice") || strings.Contains(chats, "Secret of B") {
		t.Fatalf("list_chats of tenant A:\n%s", chats)
	}
	res, err = cs.CallTool(h.ctx, &mcp.CallToolParams{Name: "list_messages", Arguments: map[string]any{"query": "only"}})
	if err != nil || strings.Contains(text(res), "b only") {
		t.Fatalf("list_messages leaks tenant B: %v %s", err, text(res))
	}
	send := &mcp.CallToolParams{Name: "send_message", Arguments: map[string]any{"recipient": "5511999990001", "message": "hi"}}
	res, err = cs.CallTool(h.ctx, send)
	if err != nil || !res.IsError || !strings.Contains(text(res), "permission denied") || !strings.Contains(text(res), "wa:send") {
		t.Fatalf("send with wa:read: %v %s", err, text(res))
	}
	if n := len(wa.SentMessages()); n != 0 {
		t.Fatalf("%d messages reached WhatsApp without wa:send", n)
	}

	// 8. Consent again, this time allowing sending: send_message reaches the fake client.
	sendToken := authorize(t, h, asm.AuthorizationEndpoint, asm.TokenEndpoint, client.ClientID, true)
	cs = connectMCP(t, h, sendToken)
	res, err = cs.CallTool(h.ctx, send)
	if err != nil || res.IsError || !strings.Contains(text(res), `"success": true`) {
		t.Fatalf("send with wa:send: %v %s", err, text(res))
	}
	sent := wa.SentMessages()
	if len(sent) != 1 || sent[0].To.User != "5511999990001" || sent[0].Msg.GetConversation() != "hi" {
		t.Fatalf("fake client got %+v", sent)
	}
}

func getJSON(t *testing.T, h *harness, u string, v any) {
	t.Helper()
	resp, body := h.bearer(http.MethodGet, u, "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d %s", u, resp.StatusCode, body)
	}
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatalf("GET %s: %v", u, err)
	}
}

// authorize runs the authorization code flow with PKCE in h.c's browser session (logging in as
// "e2e-user" when needed) and returns the access token.
func authorize(t *testing.T, h *harness, authzEndpoint, tokenEndpoint, clientID string, allowSend bool) string {
	t.Helper()
	verifier := oauth2.GenerateVerifier()
	params := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {mcpRedirect},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(verifier)},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz"},
		"scope":                 {"wa:read wa:send"},
		"resource":              {h.base + "/mcp"},
	}
	authz := authzEndpoint + "?" + params.Encode()
	resp, page := h.get(authz)
	if resp.StatusCode == http.StatusFound {
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if loc.Path != "/login" {
			t.Fatalf("authorize without session redirected to %s", loc)
		}
		h.login.SetUser(loginIdentity("e2e-user"))
		start := "/login/fake?return=" + url.QueryEscape(loc.Query().Get("return"))
		logintest.Login(t, h.c, h.base, start)
		resp, page = h.get(authz)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, "Claude Code") {
		t.Fatalf("consent page: %d\n%s", resp.StatusCode, page)
	}
	if !strings.Contains(page, `<input type="checkbox" name="send">`) {
		t.Fatal("the send checkbox is missing or pre-checked")
	}
	form := url.Values{"csrf": {csrfOf(t, page)}, "action": {"allow"}}
	for k, v := range params {
		form[k] = v
	}
	if allowSend {
		form.Set("send", "on")
	}
	resp, body := h.postForm("/authorize", form)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	code := loc.Query().Get("code")
	if resp.StatusCode != http.StatusFound || code == "" || loc.Query().Get("state") != "xyz" {
		t.Fatalf("consent: %d %s %s", resp.StatusCode, loc, body)
	}

	tokenForm := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {mcpRedirect},
		"client_id": {clientID}, "code_verifier": {verifier}, "resource": {h.base + "/mcp"}}
	tr, err := http.Post(tokenEndpoint, "application/x-www-form-urlencoded", strings.NewReader(tokenForm.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
		Scope       string `json:"scope"`
	}
	json.NewDecoder(tr.Body).Decode(&tok)
	wantScope := "wa:read"
	if allowSend {
		wantScope = "wa:read wa:send"
	}
	if tr.StatusCode != http.StatusOK || tok.AccessToken == "" || tok.Scope != wantScope {
		t.Fatalf("token: %d %+v", tr.StatusCode, tok)
	}
	return tok.AccessToken
}

func connectMCP(t *testing.T, h *harness, token string) *mcp.ClientSession {
	t.Helper()
	transport := &mcp.StreamableClientTransport{Endpoint: h.base + "/mcp",
		HTTPClient: &http.Client{Transport: bearerTransport{token, http.DefaultTransport}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e"}, nil).Connect(h.ctx, transport, nil)
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func text(res *mcp.CallToolResult) string {
	var b bytes.Buffer
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}
