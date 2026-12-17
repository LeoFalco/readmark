package mcp_test

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/hub/internal/bridge"
	"github.com/LeoFalco/hub/internal/bridge/bridgetest"
	"github.com/LeoFalco/hub/internal/db/dbtest"
	hubmcp "github.com/LeoFalco/hub/internal/mcp"
	"github.com/LeoFalco/hub/internal/store"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mau.fi/whatsmeow/types"
)

var update = flag.Bool("update", false, "rewrite testdata/golden/tools.json for the tools that changed")

const (
	alice   = "5511999990001@s.whatsapp.net"
	bob     = "5511999990002@s.whatsapp.net"
	family  = "120363000000000001@g.us"
	lidChat = "123456789012345@lid"
	own     = "5511000000000"
)

// The golden files were recorded in this zone.
func TestMain(m *testing.M) {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		panic(err)
	}
	time.Local = loc
	dbtest.Main(m)
}

func ts(hour int) time.Time {
	return time.Date(2024, 5, 1, hour, 0, 0, 0, time.Local)
}

type env struct {
	ctx     context.Context
	store   *store.Store
	a, b    uuid.UUID
	wa      *bridgetest.Fake
	srv     *httptest.Server
	clients bridgetest.Clients
}

// setup seeds tenant A with the data the golden calls were recorded on, tenant B with a chat of its
// own, and serves the MCP handler behind a bearer middleware whose tokens are "<a|b>-<scopes>".
func setup(t *testing.T) *env {
	t.Helper()
	d := dbtest.Open(t)
	ctx := context.Background()
	// Restart the message sequence, which the golden cursors name.
	if _, err := d.Admin.Exec(ctx, "TRUNCATE tenants, chats, messages, contacts RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	e := &env{ctx: ctx, store: store.New(d.App), wa: bridgetest.NewFake(own)}
	for _, id := range []*uuid.UUID{&e.a, &e.b} {
		if err := d.Admin.QueryRow(ctx, "INSERT INTO tenants DEFAULT VALUES RETURNING id").Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []store.Chat{{JID: alice, Name: "Alice", LastMessageTime: ts(12)}, {JID: bob, Name: "Bob"},
		{JID: family, Name: "Family", LastMessageTime: ts(14)}, {JID: lidChat, LastMessageTime: ts(15)}} {
		must(e.store.StoreChat(ctx, e.a, c))
	}
	must(e.store.MarkChatRead(ctx, e.a, alice, ts(10)))
	for _, m := range []store.Message{
		{ID: "m1", ChatJID: alice, Sender: "5511999990001", Content: "hello there", Timestamp: ts(10)},
		{ID: "m2", ChatJID: alice, Sender: own, Content: "hi Alice", Timestamp: ts(11), IsFromMe: true},
		{ID: "m3", ChatJID: alice, Sender: "5511999990001", Content: "look at this", Timestamp: ts(12), MediaType: "image"},
		{ID: "g1", ChatJID: family, Sender: "5511999990001", Content: "group hello", Timestamp: ts(13)},
		{ID: "g2", ChatJID: family, Sender: "5511999990003", Content: "dinner at eight", Timestamp: ts(14)},
		{ID: "l1", ChatJID: lidChat, Sender: "123456789012345", Content: "from a lid", Timestamp: ts(15)},
	} {
		must(e.store.StoreMessage(ctx, e.a, m))
	}
	for _, c := range []store.Contact{
		{JID: "5511999990003@s.whatsapp.net", FirstName: "Carol", FullName: "Carol Smith", PushName: "carol"},
		{JID: "5511999990004@s.whatsapp.net", PushName: "Dave"},
		{JID: "5511999990005@s.whatsapp.net", BusinessName: "Eve Shop"},
	} {
		must(e.store.UpsertContact(ctx, e.a, c))
	}
	pn, lid := types.NewJID("5511999990005", types.DefaultUserServer), types.NewJID("123456789012345", types.HiddenUserServer)
	e.wa.LIDs[pn], e.wa.LIDs[lid] = lid, pn

	must(e.store.StoreChat(ctx, e.b, store.Chat{JID: "5511888880000@s.whatsapp.net", Name: "Secret of B", LastMessageTime: ts(9)}))
	must(e.store.StoreMessage(ctx, e.b, store.Message{ID: "b1", ChatJID: "5511888880000@s.whatsapp.net", Sender: "5511888880000", Content: "b only", Timestamp: ts(9)}))

	e.clients = bridgetest.Clients{e.a: e.wa}
	log := slog.New(slog.DiscardHandler)
	handler := hubmcp.NewHandler(hubmcp.Deps{Store: e.store, Bridge: bridge.New(e.store, e.clients, log), Log: log, PollInterval: 10 * time.Millisecond})
	e.srv = httptest.NewServer(auth.RequireBearerToken(e.verify, nil)(handler))
	t.Cleanup(e.srv.Close)
	return e
}

// verify is the test middleware's token check: "a-read+send" is tenant A with both scopes, and
// "none-read" names no tenant.
func (e *env) verify(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	who, scopes, ok := strings.Cut(token, "-")
	if !ok {
		return nil, auth.ErrInvalidToken
	}
	info := &auth.TokenInfo{Expiration: time.Now().Add(time.Hour), Extra: map[string]any{}}
	for _, s := range strings.Split(scopes, "+") {
		info.Scopes = append(info.Scopes, "wa:"+s)
	}
	switch who {
	case "a":
		info.Extra[hubmcp.TenantKey] = e.a.String()
	case "b":
		info.Extra[hubmcp.TenantKey] = e.b.String()
	case "bad":
		info.Extra[hubmcp.TenantKey] = "not-a-uuid"
	}
	return info, nil
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// connect opens an MCP client session over Streamable HTTP with the token.
func (e *env) connect(t *testing.T, token string) *mcp.ClientSession {
	t.Helper()
	transport := &mcp.StreamableClientTransport{Endpoint: e.srv.URL,
		HTTPClient: &http.Client{Transport: bearer{token, http.DefaultTransport}}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(e.ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// normalize round-trips through JSON so values compare as the client decodes them.
func normalize(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

func jsonEqual(a, b any) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return string(ra) == string(rb)
}

// pythonToGo maps the texts the Go port changed on purpose.
var pythonToGo = strings.NewReplacer(
	"Invalid date format for 'after': yesterday. Please use ISO-8601 format.", "invalid date format for 'after': yesterday (use ISO-8601)",
	"Message with ID missing not found", "message with ID missing not found",
	"Invalid cursor: bad", "invalid cursor: bad",
)

type goldenCall struct {
	Tool   string         `json:"tool"`
	Args   map[string]any `json:"args"`
	Result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError           bool `json:"isError"`
		StructuredContent any  `json:"structuredContent"`
	} `json:"result"`
}

func texts(res *mcp.CallToolResult) []string {
	var out []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			out = append(out, tc.Text)
		}
	}
	return out
}

// TestParityWithUpstream replays the read calls recorded from the upstream server (testdata/golden)
// against tenant A's store. When a tool changes its output on purpose, edit the recorded result.
func TestParityWithUpstream(t *testing.T) {
	e := setup(t)
	cs := e.connect(t, "a-read")

	var calls []goldenCall
	readJSON(t, "testdata/golden/calls.json", &calls)
	for _, c := range calls {
		raw, _ := json.Marshal(c.Args)
		t.Run(c.Tool+" "+string(raw), func(t *testing.T) {
			res, err := cs.CallTool(e.ctx, &mcp.CallToolParams{Name: c.Tool, Arguments: c.Args})
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, content := range c.Result.Content {
				want = append(want, pythonToGo.Replace(content.Text))
			}
			if got, exp := strings.Join(texts(res), "\n---\n"), strings.Join(want, "\n---\n"); got != exp {
				t.Errorf("content\n got: %s\nwant: %s", got, exp)
			}
			if res.IsError != c.Result.IsError {
				t.Errorf("isError %v, want %v", res.IsError, c.Result.IsError)
			}
			wantStructured := c.Result.StructuredContent
			if wantStructured != nil {
				raw, _ := json.Marshal(wantStructured)
				json.Unmarshal([]byte(pythonToGo.Replace(string(raw))), &wantStructured)
			}
			if got := normalize(t, res.StructuredContent); !jsonEqual(got, wantStructured) {
				t.Errorf("structuredContent\n got: %v\nwant: %v", got, wantStructured)
			}
		})
	}
}

type goldenTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema struct {
		Properties map[string]struct {
			Default any   `json:"default"`
			Enum    []any `json:"enum"`
		} `json:"properties"`
		Required []string `json:"required"`
	} `json:"inputSchema"`
}

// cleanDoc removes the docstring indentation the upstream descriptions kept.
func cleanDoc(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = strings.TrimPrefix(lines[i], "    ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// indentDoc is the reverse of cleanDoc, to record a Go description in the upstream form.
func indentDoc(s string) string {
	lines := strings.Split(s, "\n")
	for i := 1; i < len(lines); i++ {
		if lines[i] != "" {
			lines[i] = "    " + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

// toolDiffs compares a tool with its golden record and returns the differences.
func toolDiffs(t *testing.T, tool *mcp.Tool, w goldenTool) []string {
	var diffs []string
	if d := cleanDoc(w.Description); tool.Description != d {
		diffs = append(diffs, fmt.Sprintf("description\n got: %q\nwant: %q", tool.Description, d))
	}
	schema := normalize(t, tool.InputSchema).(map[string]any)
	props, _ := schema["properties"].(map[string]any)
	if len(props) != len(w.InputSchema.Properties) {
		diffs = append(diffs, fmt.Sprintf("properties %v, want %v", props, w.InputSchema.Properties))
	}
	for name, p := range w.InputSchema.Properties {
		gp, ok := props[name].(map[string]any)
		if !ok {
			diffs = append(diffs, "missing argument "+name)
			continue
		}
		if p.Default != nil && !jsonEqual(gp["default"], p.Default) {
			diffs = append(diffs, fmt.Sprintf("%s default %v, want %v", name, gp["default"], p.Default))
		}
		if p.Enum != nil && !jsonEqual(gp["enum"], p.Enum) {
			diffs = append(diffs, fmt.Sprintf("%s enum %v, want %v", name, gp["enum"], p.Enum))
		}
	}
	var required []string
	names, _ := schema["required"].([]any)
	for _, name := range names {
		required = append(required, name.(string))
	}
	slices.Sort(required)
	if want := slices.Sorted(slices.Values(w.InputSchema.Required)); !slices.Equal(required, want) {
		diffs = append(diffs, fmt.Sprintf("required %v, want %v", required, w.InputSchema.Required))
	}
	return diffs
}

// TestToolListMatchesGolden checks every tool against testdata/golden/tools.json, recorded from the
// upstream server and updated by hand (-update) where the hosted tools changed on purpose.
func TestToolListMatchesGolden(t *testing.T) {
	e := setup(t)
	cs := e.connect(t, "a-read")
	got, err := cs.ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	const path = "testdata/golden/tools.json"
	if *update {
		updateGolden(t, path, got.Tools)
	}
	var want []goldenTool
	readJSON(t, path, &want)
	byName := map[string]*mcp.Tool{}
	for _, tool := range got.Tools {
		byName[tool.Name] = tool
	}
	if len(got.Tools) != len(want) {
		t.Errorf("%d tools, want %d", len(got.Tools), len(want))
	}
	for _, w := range want {
		tool := byName[w.Name]
		if tool == nil {
			t.Errorf("missing tool %s", w.Name)
			continue
		}
		for _, d := range toolDiffs(t, tool, w) {
			t.Errorf("%s: %s", w.Name, d)
		}
	}
}

// updateGolden keeps the records of the unchanged tools as they are, replaces those of the changed
// ones and drops the removed ones.
func updateGolden(t *testing.T, path string, tools []*mcp.Tool) {
	var old []map[string]any
	readJSON(t, path, &old)
	var typed []goldenTool
	readJSON(t, path, &typed)
	byName := map[string]*mcp.Tool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	record := func(tool *mcp.Tool) map[string]any {
		return map[string]any{"name": tool.Name, "description": indentDoc(tool.Description),
			"inputSchema": normalize(t, tool.InputSchema)}
	}
	// The recorded order first, then the new tools.
	var out []map[string]any
	for i, w := range typed {
		tool := byName[w.Name]
		switch {
		case tool == nil:
		case len(toolDiffs(t, tool, w)) == 0:
			out = append(out, old[i])
		default:
			out = append(out, record(tool))
		}
		delete(byName, w.Name)
	}
	for _, tool := range tools {
		if byName[tool.Name] != nil {
			out = append(out, record(tool))
		}
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		t.Fatal(err)
	}
}

// The Args section of each description is what the model reads about the arguments, so it must
// name every argument of the schema, and only those, with the schema's default.
func TestDescriptionsMatchTheSchemas(t *testing.T) {
	e := setup(t)
	cs := e.connect(t, "a-read")
	got, err := cs.ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	arg := regexp.MustCompile(`^    (\w+): .*?(?:\(default (.+)\))?$`)
	pythonJSON := strings.NewReplacer("True", "true", "False", "false")
	for _, tool := range got.Tools {
		props, _ := normalize(t, tool.InputSchema).(map[string]any)["properties"].(map[string]any)
		_, args, _ := strings.Cut(tool.Description, "Args:\n")
		args, _, _ = strings.Cut(args, "\n\n")
		described := map[string]bool{}
		for _, line := range strings.Split(args, "\n") {
			m := arg.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			described[m[1]] = true
			prop, ok := props[m[1]].(map[string]any)
			if !ok {
				t.Errorf("%s describes %s, which is not an argument", tool.Name, m[1])
				continue
			}
			var want any
			if m[2] != "" && (json.Unmarshal([]byte(pythonJSON.Replace(m[2])), &want) != nil || !jsonEqual(want, prop["default"])) {
				t.Errorf("%s.%s: described default %s, schema default %v", tool.Name, m[1], m[2], prop["default"])
			}
		}
		for name := range props {
			if !described[name] {
				t.Errorf("%s does not describe argument %s", tool.Name, name)
			}
		}
	}
}
