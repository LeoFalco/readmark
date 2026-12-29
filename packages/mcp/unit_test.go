package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/packages/bridgeapi"
	"github.com/LeoFalco/readmark/packages/tools"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func fakeCommand(t *testing.T, name, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func swap[T any](t *testing.T, target *T, value T) {
	t.Helper()
	saved := *target
	*target = value
	t.Cleanup(func() { *target = saved })
}

// An ffmpeg that writes "converted" to its output (the last argument) and logs its arguments next to itself.
func fakeFFmpeg(t *testing.T) (path, argsLog string) {
	path = fakeCommand(t, "ffmpeg", `for last; do :; done; echo "$@" > "$(dirname "$0")/args"; echo converted > "$last"`)
	swap(t, &ffmpegPath, path)
	return path, filepath.Join(filepath.Dir(path), "args")
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestConvertRunsFFmpegToTempOgg(t *testing.T) {
	_, argsLog := fakeFFmpeg(t)
	input := filepath.Join(t.TempDir(), "voice.m4a")
	os.WriteFile(input, []byte("x"), 0o600)
	out, err := convertToOpusOgg(input)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(out)
	if !strings.HasSuffix(out, ".ogg") || readFile(t, out) != "converted\n" {
		t.Errorf("output %s = %q", out, readFile(t, out))
	}
	if args := readFile(t, argsLog); !strings.Contains(args, "-i "+input+" -c:a libopus") || !strings.Contains(args, "-y "+out) {
		t.Errorf("ffmpeg args %q", args)
	}
}

func TestConvertFailures(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	input := filepath.Join(t.TempDir(), "voice.m4a")
	os.WriteFile(input, []byte("x"), 0o600)
	if _, err := convertToOpusOgg(filepath.Join(t.TempDir(), "missing.m4a")); err == nil || !strings.Contains(err.Error(), "input file not found") {
		t.Errorf("missing input: %v", err)
	}
	swap(t, &ffmpegPath, fakeCommand(t, "ffmpeg", "echo bad codec >&2; exit 1"))
	if _, err := convertToOpusOgg(input); err == nil || err.Error() != "ffmpeg failed: bad codec" {
		t.Errorf("ffmpeg failure: %v", err)
	}
	swap(t, &ffmpegPath, filepath.Join(t.TempDir(), "no-ffmpeg"))
	if _, err := convertToOpusOgg(input); err == nil || err.Error() != "ffmpeg is not installed" {
		t.Errorf("without ffmpeg: %v", err)
	}
	if leftovers, _ := os.ReadDir(tmp); len(leftovers) != 0 {
		t.Errorf("temporary files left behind: %v", leftovers)
	}
}

func TestSendAudioConvertsAndRemovesTemp(t *testing.T) {
	isolate(t)
	bridge := newFakeBridge(t)
	fakeFFmpeg(t)
	input := filepath.Join(t.TempDir(), "voice.m4a")
	os.WriteFile(input, []byte("x"), 0o600)
	if r := sendAudioMessage(bridgeapi.SendFileRequest{Recipient: "1", MediaPath: input}); !r.Success {
		t.Fatal(r)
	}
	sent := bridge.take()[0].JSON["media_path"].(string)
	if !strings.HasSuffix(sent, ".ogg") {
		t.Errorf("sent %s", sent)
	}
	if _, err := os.Stat(sent); !os.IsNotExist(err) {
		t.Errorf("temporary file %s was not removed", sent)
	}
	if r := sendAudioMessage(bridgeapi.SendFileRequest{Recipient: "1", MediaPath: filepath.Join(t.TempDir(), "missing.mp3")}); r.Success ||
		!strings.HasPrefix(r.Message, "Error converting file to opus ogg: input file not found") {
		t.Errorf("conversion failure: %+v", r)
	}
}

func TestTranscribeAudio(t *testing.T) {
	isolate(t)
	bridge := newFakeBridge(t)
	fakeFFmpeg(t)
	audio := filepath.Join(t.TempDir(), "audio.ogg")
	os.WriteFile(audio, []byte("x"), 0o600)
	bridge.reply = map[string]any{"success": true, "message": audio}
	swap(t, &whisperCLI, fakeCommand(t, "whisper-cli", `echo "$@" > "$(dirname "$0")/args"; printf ' Olá, all good?\n And you\n'`))

	r := transcribeAudio(bridgeapi.MessageRef{MessageID: "m1", ChatJID: alice})
	if !r.Success || *r.Text != "Olá, all good? And you" || r.FilePath != audio {
		t.Fatalf("%+v", r)
	}
	if args := readFile(t, filepath.Join(filepath.Dir(whisperCLI), "args")); !strings.HasPrefix(args, "-l pt -m "+whisperModel+" -f ") {
		t.Errorf("whisper args %q", args)
	}

	swap(t, &whisperCLI, fakeCommand(t, "whisper-cli", "echo no model >&2; exit 2"))
	if r := transcribeAudio(bridgeapi.MessageRef{MessageID: "m1", ChatJID: alice}); r.Success || r.Message != "Transcription failed: exit status 2: no model" || r.FilePath != audio {
		t.Errorf("whisper failure: %+v", r)
	}
	swap(t, &whisperCLI, filepath.Join(t.TempDir(), "no-whisper"))
	if r := transcribeAudio(bridgeapi.MessageRef{MessageID: "m1", ChatJID: alice}); !strings.Contains(r.Message, "is not installed (brew install whisper-cpp)") {
		t.Errorf("without whisper-cli: %+v", r)
	}
	swap(t, &ffmpegPath, filepath.Join(t.TempDir(), "no-ffmpeg"))
	if r := transcribeAudio(bridgeapi.MessageRef{MessageID: "m1", ChatJID: alice}); r.Message != "Transcription failed: ffmpeg is not installed" {
		t.Errorf("without ffmpeg: %+v", r)
	}
	bridge.reply = map[string]any{"success": false, "message": "expired"}
	if r := transcribeAudio(bridgeapi.MessageRef{MessageID: "m1", ChatJID: alice}); r.Success || r.Message != "Failed to download media: expired" || r.FilePath != "" {
		t.Errorf("download failure: %+v", r)
	}
}

func TestPostFailures(t *testing.T) {
	isolate(t)
	setPaths(t.TempDir(), "/bridge")
	if r := post(bridgeapi.LastSeen, bridgeapi.LastSeenRequest{}); r.Success || r.Message != "WhatsApp bridge is down (127.0.0.1:8080). Start it with `cd /bridge && ./whatsapp-bridge`." {
		t.Errorf("down: %+v", r)
	}
	reply := func(contentType string, status int, body string) Result {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", contentType)
			w.WriteHeader(status)
			w.Write([]byte(body))
		}))
		defer srv.Close()
		bridgeURL = srv.URL
		return post(bridgeapi.LastSeen, bridgeapi.LastSeenRequest{})
	}
	if r := reply("text/plain", 401, "unauthorized\n"); r.Success || r.Message != "Error: HTTP 401 - unauthorized (the bridge token is read from /bridge/store/api_token: is --bridge-dir the bridge's folder?)" {
		t.Errorf("unauthorized: %+v", r)
	}
	if r := reply("application/json", 200, "not json"); r.Success || !strings.HasPrefix(r.Message, "Request error: ") {
		t.Errorf("a body that is not JSON: %+v", r)
	}
	bridgeURL = "http://[::1"
	if r := post(bridgeapi.LastSeen, bridgeapi.LastSeenRequest{}); !strings.HasPrefix(r.Message, "Request error: ") {
		t.Errorf("bad URL: %+v", r)
	}
	if r := post(bridgeapi.Route[any]("x"), any(make(chan int))); !strings.HasPrefix(r.Message, "Request error: ") {
		t.Errorf("bad payload: %+v", r)
	}
}

// Before the bridge's first start there is no token: the call goes without one and the bridge refuses it.
func TestPostWithoutTokenSendsNoAuthorization(t *testing.T) {
	isolate(t)
	bridge := newFakeBridge(t)
	post(bridgeapi.LastSeen, bridgeapi.LastSeenRequest{Recipient: "5511"})
	if posts := bridge.take(); len(posts) != 1 || posts[0].Auth != nil {
		t.Errorf("posts = %+v, want one without Authorization", posts)
	}
}

func TestMissingDatabases(t *testing.T) {
	dir := isolate(t)
	if c := startCursor(); !strings.HasPrefix(c, "0|") {
		t.Errorf("cursor %s", c)
	}
	if contactName(alice) != "" || len(searchAddressBook("a")) != 0 || !slices.Equal(expandJIDs([]string{alice}), []string{alice}) {
		t.Error("without the session database names must be missing")
	}
	cs, _ := connect(t)
	for tool, args := range map[string]map[string]any{
		"search_contacts":            {"query": "a"},
		"list_messages":              {},
		"list_chats":                 {},
		"get_chat":                   {"chat_jid": alice},
		"get_direct_chat_by_contact": {"sender_phone_number": "5511"},
		"get_contact_chats":          {"jid": alice},
		"list_unread_chats":          {},
		"get_message_context":        {"message_id": "m1"},
		"get_last_interaction":       {"jid": alice},
		"wait_for_messages":          {"cursor": "5|2024", "timeout_seconds": 0},
	} {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || !res.IsError {
			t.Errorf("%s: no error without the database (%v)", tool, err)
		}
	}
	// A database without the tables, as when the bridge has not created them yet.
	messagesDBPath = filepath.Join(dir, "empty.db")
	sessionDBPath = messagesDBPath
	execSQL(t, messagesDBPath, "CREATE TABLE x (y)")
	if _, err := searchContacts("a"); err == nil {
		t.Error("search_contacts on a broken database")
	}
	if len(searchAddressBook("a")) != 0 {
		t.Error("address book on a broken database")
	}
}

func TestChatNameReplacesTheNumberOnly(t *testing.T) {
	dir := isolate(t)
	messagesDB(t, dir)
	if chatName(alice, "Alice") != "Alice" || chatName(alice, "5511999990001") != "5511999990001" ||
		chatName(lidChat, "") != lidChat {
		t.Error("chat names")
	}
	sessionDB(t, dir)
	if chatName(lidChat, "") != "Eve Shop" || chatName("5511999990003@s.whatsapp.net", "5511999990003") != "Carol Smith" {
		t.Error("address book names")
	}
	if senderName("5511999990002") != "Bob" || senderName("999") != "999" {
		t.Error("sender names")
	}
}

func TestContextStaysInTheMessageChat(t *testing.T) {
	dir := isolate(t)
	path := messagesDB(t, dir)
	// One person's phone and @lid chats can hold the same message ID; a lookup by ID alone finds the wrong copy first.
	execArgs(t, path, "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES ('g2', ?, 'x', 'same id', ?, 0)",
		[]any{"100000000000000@lid", ts(9)})
	ctx, err := getMessageContext(tools.GetMessageContextArgs{MessageID: "g2", Before: 1, ChatJID: family})
	if err != nil || ctx.Message.Content != "dinner at eight" || len(ctx.Before) != 1 || ctx.Before[0].ID != "g1" {
		t.Errorf("%+v %v", ctx, err)
	}
	out, _ := listMessages(tools.ListMessagesArgs{ChatJID: family, Query: "dinner", Limit: 20, IncludeContext: true, ContextBefore: 1})
	if strings.Contains(out, "same id") {
		t.Error(out)
	}
	// Two messages at the chat's last time still list the chat once.
	execArgs(t, path, "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me) VALUES ('m4', ?, 'x', 'same time', ?, 0)",
		[]any{alice, ts(12)})
	chats, _ := listChats(tools.ListChatsArgs{Limit: 20, SortBy: "last_active"})
	n := 0
	for _, c := range chats {
		if c.JID == alice {
			n++
		}
	}
	if n != 1 {
		t.Errorf("alice listed %d times", n)
	}
}

func TestFormatMessage(t *testing.T) {
	when := tools.IsoTime{Time: time.Date(2024, 5, 1, 12, 0, 0, 0, time.Local)}
	image, name := "image", "Alice"
	m := tools.Message{Timestamp: when, Sender: "1", Content: "hi", ChatJID: alice, ID: "x", MediaType: &image, Deleted: true, IsFromMe: true}
	if got := tools.FormatMessage(m); got != "[2024-05-01 12:00:00] From: Me: [deleted] [image - Message ID: x - Chat JID: "+alice+"] hi\n" {
		t.Error(got)
	}
	m = tools.Message{Timestamp: when, Sender: "1", Content: "hi", ChatName: "Chat", Edited: true, SenderName: &name}
	if got := tools.FormatMessage(m); got != "[2024-05-01 12:00:00] Chat: Chat From: Alice: [edited] hi\n" {
		t.Error(got)
	}
	if got := (tools.IsoTime{Time: when.Add(1500 * time.Millisecond)}).String(); got != "2024-05-01T12:00:01.500000-03:00" {
		t.Error(got)
	}
}

func TestStoredTimeParam(t *testing.T) {
	for in, want := range map[string]string{
		"2024-05-01":                "2024-05-01 00:00:00-03:00",
		"2024-05-01T11:30":          "2024-05-01 11:30:00-03:00",
		"2024-05-01 11:30:15.5":     "2024-05-01 11:30:15.5-03:00",
		"2024-05-01T14:30:00Z":      "2024-05-01 11:30:00-03:00",
		"2024-05-01T14:30:00+02:00": "2024-05-01 09:30:00-03:00",
	} {
		if got, err := storedTimeParam("after", in); err != nil || got != want {
			t.Errorf("%s: %s %v, want %s", in, got, err, want)
		}
	}
}

func TestWaitForMessagesWaitsForANewOne(t *testing.T) {
	dir := isolate(t)
	path := messagesDB(t, dir)
	sessionDB(t, dir)
	cursor := startCursor()
	go func() {
		time.Sleep(30 * time.Millisecond)
		insertIncoming(t, path, lidChat, "late")
	}()
	r, err := waitForMessages(context.Background(), tools.WaitForMessagesArgs{ChatJIDs: []string{"5511999990005@s.whatsapp.net"}, Cursor: cursor, TimeoutSeconds: 5})
	if err != nil || r.TimedOut || len(r.Messages) != 1 || r.Messages[0].Content != "late" {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = waitForMessages(context.Background(), tools.WaitForMessagesArgs{Cursor: r.Cursor, TimeoutSeconds: 0.05})
	if err != nil || !r.TimedOut || len(r.Messages) != 0 {
		t.Errorf("%+v %v", r, err)
	}
	// An empty list of chats, as a model may send, means all chats.
	insertIncoming(t, path, alice, "any chat")
	r, err = waitForMessages(context.Background(), tools.WaitForMessagesArgs{ChatJIDs: []string{}, Cursor: r.Cursor, TimeoutSeconds: 1})
	if err != nil || len(r.Messages) != 1 || r.Messages[0].Content != "any chat" {
		t.Errorf("empty chat list: %+v %v", r, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := waitForMessages(ctx, tools.WaitForMessagesArgs{TimeoutSeconds: 5}); err != context.Canceled {
		t.Errorf("cancelled wait: %v", err)
	}
}

func TestChannelNotification(t *testing.T) {
	when := tools.IsoTime{Time: time.Date(2024, 5, 1, 12, 0, 0, 0, time.Local)}
	name, image := "Alice", "image"
	got := channelNotification(tools.Message{Timestamp: when, Sender: "5511999990001", Content: "oi", ChatJID: alice, ID: "x1", ChatName: "Alice", SenderName: &name})
	want := channelEvent{Content: "oi", Meta: map[string]string{"chat_jid": alice, "chat_name": "Alice", "sender": "5511999990001",
		"sender_name": "Alice", "message_id": "x1", "timestamp": "2024-05-01T12:00:00-03:00"}}
	if !jsonEqual(got, want) {
		t.Errorf("%+v", got)
	}
	got = channelNotification(tools.Message{Timestamp: when, Sender: "1", ChatJID: alice, ID: "x2", MediaType: &image})
	if got.Content != "[image]" || got.Meta["chat_name"] != "" || got.Meta["sender_name"] != "" {
		t.Errorf("%+v", got)
	}
}

func TestChannelTransportNotifyFailures(t *testing.T) {
	ctx := context.Background()
	a, b := mcp.NewInMemoryTransports()
	transport := &channelTransport{Transport: a}
	if err := transport.notify(ctx, "x", nil); err == nil {
		t.Error("notify before connecting")
	}
	if _, err := transport.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	if err := transport.notify(ctx, "x", make(chan int)); err == nil {
		t.Error("notify with params that do not marshal")
	}
}

func TestWatcherEmitsOnlyWatchedChats(t *testing.T) {
	dir := isolate(t)
	path := messagesDB(t, dir)
	sessionDB(t, dir)
	events := make(chan channelEvent, 10)
	failFor := "fail"
	w := &channelWatcher{interval: 5 * time.Millisecond, send: func(_ context.Context, method string, params any) error {
		e := params.(channelEvent)
		if e.Content == failFor {
			return context.DeadlineExceeded
		}
		events <- e
		return nil
	}}
	defer w.unwatch()

	if r := watchChats(w, nil); r.Success || r.Message != "chat_jids must not be empty" {
		t.Errorf("%+v", r)
	}
	// The @lid chat is the same person as this phone number.
	watchChats(w, []string{"5511999990005@s.whatsapp.net"})
	insertIncoming(t, path, alice, "not watched")
	insertIncoming(t, path, lidChat, "fail")
	insertIncoming(t, path, lidChat, "watched")
	if e := <-events; e.Content != "watched" || e.Meta["chat_name"] != "Eve Shop" {
		t.Errorf("%+v", e)
	}
	// Watching again replaces the chats.
	watchChats(w, []string{alice})
	insertIncoming(t, path, alice, "now watched")
	if e := <-events; e.Content != "now watched" {
		t.Errorf("%+v", e)
	}
	w.unwatch()
	insertIncoming(t, path, alice, "after unwatch")
	select {
	case e := <-events:
		t.Errorf("event after unwatch: %+v", e)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestRunWatchPrintsOneJSONLinePerMessage(t *testing.T) {
	dir := isolate(t)
	path := messagesDB(t, dir)
	var out syncBuffer
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	setPaths(t.TempDir(), dir) // run() points the paths at <bridge-dir>/store
	os.MkdirAll(filepath.Join(dir, "store"), 0o755)
	os.Rename(path, filepath.Join(dir, "store", "messages.db"))
	path = filepath.Join(dir, "store", "messages.db")
	go func() {
		done <- run(ctx, []string{"watch", "--bridge-dir", dir, "--chat", alice, "--chat", family, "--interval", "0.005"}, &out)
	}()
	// The watch only sees what arrives after it started, so probe until it prints something.
	// Lines come out in arrival order, so every probe is printed before "first".
	deadline := time.Now().Add(2 * time.Second)
	for i := 0; out.String() == "" && time.Now().Before(deadline); i++ {
		insertIncoming(t, path, alice, fmt.Sprintf("probe %d", i))
		time.Sleep(5 * time.Millisecond)
	}
	insertIncoming(t, path, bob, "other chat")
	insertIncoming(t, path, alice, "first")
	insertIncoming(t, path, family, "second")
	for !strings.Contains(out.String(), `"second"`) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	lines = slices.DeleteFunc(lines, func(l string) bool { return strings.Contains(l, `"content":"probe `) })
	if len(lines) != 2 {
		t.Fatalf("%q", out.String())
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil || m["content"] != "first" || m["chat_jid"] != alice {
		t.Errorf("%s %v", lines[0], err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &m); err != nil || m["content"] != "second" || m["chat_jid"] != family {
		t.Errorf("%s %v", lines[1], err)
	}
	if err := run(context.Background(), []string{"watch", "--nope"}, &out); err == nil {
		t.Error("unknown flag")
	}
	// A database error goes to stderr, never to stdout.
	messagesDBPath = filepath.Join(dir, "missing.db")
	var quiet syncBuffer
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := runWatch(ctx, nil, 5*time.Millisecond, &quiet); err != nil || quiet.String() != "" {
		t.Errorf("%v %q", err, quiet.String())
	}
}

func TestInstructionsNameThePaths(t *testing.T) {
	setPaths("/srv/mcp", "/srv/bridge")
	text := instructions()
	for _, want := range []string{"Start: `cd /srv/bridge && ./whatsapp-bridge`", "`/srv/mcp/whatsapp-mcp-server watch --chat <jid>`"} {
		if !strings.Contains(text, want) {
			t.Errorf("instructions miss %q", want)
		}
	}
}

// The Args section of each description is what the model reads about the arguments, so it must name
// every argument of the schema, and only those, with the schema's default.
func TestDescriptionsMatchTheSchemas(t *testing.T) {
	isolate(t)
	cs, _ := connect(t)
	got, err := cs.ListTools(context.Background(), nil)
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

func TestDeclaresChannelCapability(t *testing.T) {
	isolate(t)
	cs, _ := connect(t)
	caps := cs.InitializeResult().Capabilities
	if _, ok := caps.Experimental["claude/channel"]; !ok || caps.Tools == nil {
		t.Errorf("%+v", caps)
	}
}

// syncBuffer is a bytes.Buffer safe to read while another goroutine writes.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestWatchChatsDeliversChannelEvents drives the whole server with a raw JSON-RPC client, which sees the
// notifications/claude/channel messages the SDK client would drop.
func TestWatchChatsDeliversChannelEvents(t *testing.T) {
	dir := isolate(t)
	path := messagesDB(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientT, serverT := mcp.NewInMemoryTransports()
	transport := &channelTransport{Transport: serverT}
	watcher := &channelWatcher{send: transport.notify, interval: 5 * time.Millisecond}
	defer watcher.unwatch()
	ss, err := newServer(watcher).Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	conn, err := clientT.Connect(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	call := func(id int64, method string, params any) {
		t.Helper()
		raw, _ := json.Marshal(params)
		msg := &jsonrpc.Request{Method: method, Params: raw}
		if id > 0 {
			msg.ID, _ = jsonrpc.MakeID(float64(id))
		}
		if err := conn.Write(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	call(1, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "raw", "version": "0"}})
	if _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	call(0, "notifications/initialized", map[string]any{})
	call(2, "tools/call", map[string]any{"name": "watch_chats", "arguments": map[string]any{"chat_jids": []string{alice}}})
	if _, err := conn.Read(ctx); err != nil {
		t.Fatal(err)
	}
	insertIncoming(t, path, alice, "are you there?")
	msg, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req, ok := msg.(*jsonrpc.Request)
	if !ok || req.Method != "notifications/claude/channel" {
		t.Fatalf("%#v", msg)
	}
	var event channelEvent
	if err := json.Unmarshal(req.Params, &event); err != nil || event.Content != "are you there?" ||
		event.Meta["chat_jid"] != alice || event.Meta["chat_name"] != "Alice" {
		t.Errorf("%s %v", req.Params, err)
	}
}
