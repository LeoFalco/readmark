//go:build upstream

package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	alice   = "5511999990001@s.whatsapp.net"
	bob     = "5511999990002@s.whatsapp.net"
	family  = "120363000000000001@g.us"
	lidChat = "123456789012345@lid"
	own     = "5511000000000@s.whatsapp.net"
)

// The golden files were recorded in this zone; times are stored as local time with the offset.
func TestMain(m *testing.M) {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		panic(err)
	}
	time.Local = loc
	pollInterval = 10 * time.Millisecond
	os.Exit(m.Run())
}

func ts(hour int) string {
	return storedTime(time.Date(2024, 5, 1, hour, 0, 0, 0, time.Local))
}

// The subset of the whatsmeow store schema that contacts.go reads.
const sessionSchema = `
CREATE TABLE whatsmeow_contacts (
    our_jid TEXT, their_jid TEXT, first_name TEXT, full_name TEXT, push_name TEXT, business_name TEXT,
    PRIMARY KEY (our_jid, their_jid)
);
CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT UNIQUE NOT NULL);
`

func execSQL(t *testing.T, path string, statements ...string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

func execArgs(t *testing.T, path, statement string, rows ...[]any) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, args := range rows {
		if _, err := db.Exec(statement, args...); err != nil {
			t.Fatalf("%s %v: %v", statement, args, err)
		}
	}
}

// isolate points every path at a missing file and keeps tests off the real bridge.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing", "x.db")
	saved := []string{messagesDBPath, sessionDBPath, tokenPath, bridgeURL}
	savedReadOnly := readOnly
	messagesDBPath, sessionDBPath, tokenPath = missing, missing, filepath.Join(dir, "api_token")
	bridgeURL = "http://127.0.0.1:1"
	readOnly = false
	t.Cleanup(func() {
		messagesDBPath, sessionDBPath, tokenPath, bridgeURL = saved[0], saved[1], saved[2], saved[3]
		readOnly = savedReadOnly
	})
	return dir
}

func messagesDB(t *testing.T, dir string) string {
	t.Helper()
	schema, err := os.ReadFile("../bridge/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "messages.db")
	// WAL, as the bridge opens it, so the server reads while a test writes.
	execSQL(t, path, "PRAGMA journal_mode=WAL", string(schema))
	execArgs(t, path, "INSERT INTO chats (jid, name, last_message_time, last_read) VALUES (?, ?, ?, ?)",
		[]any{alice, "Alice", ts(12), ts(10)},
		[]any{bob, "Bob", nil, nil},
		[]any{family, "Family", ts(14), nil},
		[]any{lidChat, nil, ts(15), nil},
	)
	execArgs(t, path, "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me, media_type) VALUES (?, ?, ?, ?, ?, ?, ?)",
		[]any{"m1", alice, "5511999990001", "hello there", ts(10), 0, nil},
		[]any{"m2", alice, "5511000000000", "hi Alice", ts(11), 1, nil},
		[]any{"m3", alice, "5511999990001", "look at this", ts(12), 0, "image"},
		[]any{"g1", family, "5511999990001", "group hello", ts(13), 0, nil},
		[]any{"g2", family, "5511999990003", "dinner at eight", ts(14), 0, nil},
		[]any{"l1", lidChat, "123456789012345", "from a lid", ts(15), 0, nil},
	)
	messagesDBPath = path
	return path
}

func sessionDB(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "whatsapp.db")
	execSQL(t, path, sessionSchema, "INSERT INTO whatsmeow_lid_map VALUES ('123456789012345', '5511999990005')")
	execArgs(t, path, "INSERT INTO whatsmeow_contacts VALUES (?, ?, ?, ?, ?, ?)",
		[]any{own, "5511999990003@s.whatsapp.net", "Carol", "Carol Smith", "carol", ""},
		[]any{own, "5511999990004@s.whatsapp.net", nil, "", "Dave", nil},
		[]any{own, "5511999990005@s.whatsapp.net", nil, nil, "", "Eve Shop"},
	)
	sessionDBPath = path
	return path
}

// insertIncoming stores a message received now, as the bridge would.
func insertIncoming(t *testing.T, path, chatJID, content string) {
	t.Helper()
	execArgs(t, path, "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES (?, ?, ?, ?, ?, 0)",
		[]any{chatJID + "-" + content, chatJID, "5511999990001", content, storedTime(time.Now())})
}

type bridgePost struct {
	Path string         `json:"path"`
	JSON map[string]any `json:"json"`
	Auth *string        `json:"auth"`
}

type fakeBridge struct {
	mu    sync.Mutex
	posts []bridgePost
	reply map[string]any
}

func (f *fakeBridge) take() []bridgePost {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.posts
	f.posts = nil
	return p
}

func newFakeBridge(t *testing.T) *fakeBridge {
	t.Helper()
	f := &fakeBridge{reply: map[string]any{"success": true, "message": "done"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p := bridgePost{Path: strings.TrimPrefix(r.URL.Path, "/api/")}
		if err := json.Unmarshal(body, &p.JSON); err != nil {
			t.Errorf("bridge got %q: %v", body, err)
		}
		if auth := r.Header.Get("Authorization"); auth != "" {
			p.Auth = &auth
		}
		f.mu.Lock()
		f.posts = append(f.posts, p)
		reply := f.reply
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	bridgeURL = srv.URL
	return f
}

// connect runs the server in memory and returns a client session and the server's channel watcher.
func connect(t *testing.T) (*mcp.ClientSession, *channelWatcher) {
	t.Helper()
	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	transport := &channelTransport{Transport: serverT}
	watcher := &channelWatcher{send: transport.notify, interval: 10 * time.Millisecond}
	t.Cleanup(watcher.unwatch)
	ss, err := newServer(watcher).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, watcher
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

// pythonToGo maps the texts the port changed on purpose.
var pythonToGo = strings.NewReplacer(
	"Invalid date format for 'after': yesterday. Please use ISO-8601 format.", "invalid date format for 'after': yesterday (use ISO-8601)",
	"Message with ID missing not found", "message with ID missing not found",
	"Invalid cursor: bad", "invalid cursor: bad",
	"run watch.py in the background", "run `whatsapp-mcp-server watch` in the background",
	"`watch.py`", "`whatsapp-mcp-server watch`",
	"done locally with faster-whisper", "done locally with whisper.cpp",
)

type goldenCall struct {
	Tool   string         `json:"tool"`
	Label  string         `json:"label"`
	Args   map[string]any `json:"args"`
	Posts  []bridgePost   `json:"posts"`
	Result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError           bool `json:"isError"`
		StructuredContent any  `json:"structuredContent"`
	} `json:"result"`
}

// TestParityWithPythonServer replays every call recorded from the Python server this one replaced
// (testdata/golden). When a tool changes its output on purpose, edit the recorded result by hand.
func TestParityWithPythonServer(t *testing.T) {
	dir := isolate(t)
	messagesDB(t, dir)
	sessionDB(t, dir)
	os.WriteFile(tokenPath, []byte("secret\n"), 0o600)
	bridge := newFakeBridge(t)
	cs, _ := connect(t)

	var calls []goldenCall
	readJSON(t, "testdata/golden/calls.json", &calls)
	for _, c := range calls {
		t.Run(c.Tool+" "+c.Label, func(t *testing.T) {
			if c.Label == "bridge error" {
				bridge.reply = map[string]any{"success": false, "message": "boom"}
				defer func() { bridge.reply = map[string]any{"success": true, "message": "done"} }()
			}
			readOnly = c.Label == "read only"
			defer func() { readOnly = false }()

			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: c.Tool, Arguments: c.Args})
			if err != nil {
				t.Fatal(err)
			}
			var texts []string
			for _, content := range res.Content {
				texts = append(texts, content.(*mcp.TextContent).Text)
			}
			var want []string
			for _, content := range c.Result.Content {
				want = append(want, pythonToGo.Replace(content.Text))
			}
			if got, exp := strings.Join(texts, "\n---\n"), strings.Join(want, "\n---\n"); got != exp {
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
			if got, want := bridge.take(), c.Posts; (len(got) > 0 || len(want) > 0) && !jsonEqual(normalize(t, got), normalize(t, want)) {
				t.Errorf("bridge posts\n got: %v\nwant: %v", got, want)
			}
		})
	}
}

func jsonEqual(a, b any) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return string(ra) == string(rb)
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

// cleanDoc removes the docstring indentation the Python descriptions kept, as Python did for its docstrings.
func cleanDoc(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = strings.TrimPrefix(lines[i], "    ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func TestToolListMatchesPythonServer(t *testing.T) {
	isolate(t)
	cs, _ := connect(t)
	var want []goldenTool
	readJSON(t, "testdata/golden/tools.json", &want)
	got, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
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
		if d := pythonToGo.Replace(cleanDoc(w.Description)); tool.Description != d {
			t.Errorf("%s description\n got: %q\nwant: %q", w.Name, tool.Description, d)
		}
		schema := normalize(t, tool.InputSchema).(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		if len(props) != len(w.InputSchema.Properties) {
			t.Errorf("%s properties %v, want %v", w.Name, props, w.InputSchema.Properties)
		}
		for name, p := range w.InputSchema.Properties {
			gp, ok := props[name].(map[string]any)
			if !ok {
				t.Errorf("%s: missing argument %s", w.Name, name)
				continue
			}
			if p.Default != nil && !jsonEqual(gp["default"], p.Default) {
				t.Errorf("%s.%s default %v, want %v", w.Name, name, gp["default"], p.Default)
			}
			if p.Enum != nil && !jsonEqual(gp["enum"], p.Enum) {
				t.Errorf("%s.%s enum %v, want %v", w.Name, name, gp["enum"], p.Enum)
			}
		}
		// Order carries no meaning in "required".
		var required []string
		names, _ := schema["required"].([]any)
		for _, name := range names {
			required = append(required, name.(string))
		}
		slices.Sort(required)
		if want := slices.Sorted(slices.Values(w.InputSchema.Required)); !slices.Equal(required, want) {
			t.Errorf("%s required %v, want %v", w.Name, required, w.InputSchema.Required)
		}
	}
}
