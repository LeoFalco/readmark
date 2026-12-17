package mcp_test

import (
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/hub/internal/bridge"
	hubmcp "github.com/LeoFalco/hub/internal/mcp"
	"github.com/LeoFalco/hub/internal/store"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func call(t *testing.T, e *env, cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(e.ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return res
}

func TestListToolsOverHTTP(t *testing.T) {
	e := setup(t)
	got, err := e.connect(t, "a-read").ListTools(e.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range got.Tools {
		names = append(names, tool.Name)
	}
	joined := strings.Join(names, " ")
	for _, want := range []string{"list_chats", "send_message", "send_file", "download_media", "wait_for_messages"} {
		if !strings.Contains(joined, want) {
			t.Errorf("tools/list misses %s: %s", want, joined)
		}
	}
	for _, dropped := range []string{"transcribe_audio", "watch_chats", "unwatch_chats"} {
		if strings.Contains(joined, dropped) {
			t.Errorf("tools/list still has %s", dropped)
		}
	}
}

func TestReadToolsSeeOnlyTheTokensTenant(t *testing.T) {
	e := setup(t)
	chatsOf := func(token string) string {
		res := call(t, e, e.connect(t, token), "list_chats", map[string]any{"limit": 50})
		if res.IsError {
			t.Fatalf("%s: %v", token, texts(res))
		}
		return strings.Join(texts(res), "\n")
	}
	a, b := chatsOf("a-read"), chatsOf("b-read")
	if !strings.Contains(a, "Family") || strings.Contains(a, "Secret of B") {
		t.Errorf("tenant A sees:\n%s", a)
	}
	if !strings.Contains(b, "Secret of B") || strings.Contains(b, "Family") || strings.Contains(b, "Alice") {
		t.Errorf("tenant B sees:\n%s", b)
	}
	res := call(t, e, e.connect(t, "b-read"), "list_messages", map[string]any{"query": "hello"})
	if out := strings.Join(texts(res), ""); strings.Contains(out, "hello there") {
		t.Errorf("tenant B reads A's messages: %s", out)
	}
}

func TestScopes(t *testing.T) {
	e := setup(t)
	args := map[string]any{"recipient": "5511999990001", "message": "hi"}

	res := call(t, e, e.connect(t, "a-read"), "send_message", args)
	if !res.IsError || !strings.Contains(strings.Join(texts(res), ""), "wa:send") {
		t.Fatalf("send with wa:read only: %+v", texts(res))
	}
	if n := len(e.wa.SentMessages()); n != 0 {
		t.Fatalf("%d messages sent without wa:send", n)
	}

	res = call(t, e, e.connect(t, "a-send"), "list_chats", nil)
	if !res.IsError || !strings.Contains(strings.Join(texts(res), ""), "wa:read") {
		t.Fatalf("read with wa:send only: %+v", texts(res))
	}

	res = call(t, e, e.connect(t, "a-read+send"), "send_message", args)
	if res.IsError || !strings.Contains(strings.Join(texts(res), ""), `"success": true`) {
		t.Fatalf("send with wa:send: %+v", texts(res))
	}
	sent := e.wa.SentMessages()
	if len(sent) != 1 || sent[0].To.User != "5511999990001" || sent[0].Msg.GetConversation() != "hi" {
		t.Fatalf("fake client got %+v", sent)
	}

	// Tenant B has no session: the send fails in the result, not on A's client.
	res = call(t, e, e.connect(t, "b-read+send"), "send_message", args)
	if !strings.Contains(strings.Join(texts(res), ""), "not connected") || len(e.wa.SentMessages()) != 1 {
		t.Fatalf("send of a tenant without a session: %+v", texts(res))
	}

	for _, token := range []string{"none-read", "bad-read"} {
		if _, err := e.connect(t, token).CallTool(e.ctx, &mcp.CallToolParams{Name: "list_chats"}); err == nil ||
			!strings.Contains(err.Error(), "tenant") {
			t.Errorf("%s: err = %v, want a missing tenant error", token, err)
		}
	}
}

func TestSendFileAndDownloadMedia(t *testing.T) {
	e := setup(t)
	cs := e.connect(t, "a-read+send")

	res := call(t, e, cs, "send_file", map[string]any{"recipient": "5511999990001", "filename": "a.pdf",
		"content_base64": base64.StdEncoding.EncodeToString([]byte("%PDF-1"))})
	if !strings.Contains(strings.Join(texts(res), ""), `"success": true`) {
		t.Fatalf("send_file: %v", texts(res))
	}
	if doc := e.wa.SentMessages()[0].Msg.GetDocumentMessage(); doc.GetFileName() != "a.pdf" {
		t.Fatalf("sent %+v", e.wa.SentMessages()[0].Msg)
	}
	res = call(t, e, cs, "send_file", map[string]any{"recipient": "5511999990001", "filename": "a.pdf", "content_base64": "%%%"})
	if !strings.Contains(strings.Join(texts(res), ""), "not valid base64") {
		t.Fatalf("bad base64: %v", texts(res))
	}

	if err := e.store.StoreMessage(e.ctx, e.a, store.Message{ID: "pic", ChatJID: alice, Sender: "5511999990001", Timestamp: time.Now(),
		MediaType: "image", Filename: "image.jpg", URL: "https://mmg.whatsapp.net/v/x.enc", MediaKey: []byte{1},
		FileSHA256: []byte{2}, FileEncSHA256: []byte{3}, FileLength: 4}); err != nil {
		t.Fatal(err)
	}
	e.wa.Media = []byte("jpeg")
	res = call(t, e, cs, "download_media", map[string]any{"chat_jid": alice, "message_id": "pic"})
	if len(res.Content) != 2 {
		t.Fatalf("download_media content %+v", res.Content)
	}
	img, ok := res.Content[1].(*mcp.ImageContent)
	if !ok || string(img.Data) != "jpeg" || img.MIMEType != "image/jpeg" {
		t.Fatalf("image content %+v", res.Content[1])
	}
	var info map[string]any
	json.Unmarshal([]byte(texts(res)[0]), &info)
	if info["success"] != true || info["size"] != float64(4) {
		t.Fatalf("download info %v", info)
	}
}

func TestWaitForMessagesWaitsForANewOne(t *testing.T) {
	e := setup(t)
	cs := e.connect(t, "a-read")

	go func() {
		time.Sleep(200 * time.Millisecond)
		e.store.StoreMessage(e.ctx, e.a, store.Message{ID: "new", ChatJID: alice, Sender: "5511999990001", Content: "are you there?", Timestamp: time.Now()})
		e.store.StoreMessage(e.ctx, e.b, store.Message{ID: "newb", ChatJID: alice, Sender: "5511999990001", Content: "B's", Timestamp: time.Now()})
	}()
	res := call(t, e, cs, "wait_for_messages", map[string]any{"timeout_seconds": 10})
	var got struct {
		Result struct {
			Messages []struct {
				ID       string `json:"id"`
				ChatName string `json:"chat_name"`
			} `json:"messages"`
			Cursor   string `json:"cursor"`
			TimedOut bool   `json:"timed_out"`
		} `json:"result"`
	}
	raw, _ := json.Marshal(res.StructuredContent)
	json.Unmarshal(raw, &got)
	if len(got.Result.Messages) != 1 || got.Result.Messages[0].ID != "new" || got.Result.Messages[0].ChatName != "Alice" || got.Result.TimedOut {
		t.Fatalf("wait result %s", raw)
	}
	res = call(t, e, cs, "wait_for_messages", map[string]any{"timeout_seconds": 0, "cursor": got.Result.Cursor})
	raw, _ = json.Marshal(res.StructuredContent)
	if !strings.Contains(string(raw), `"timed_out":true`) || !strings.Contains(string(raw), `"messages":[]`) {
		t.Fatalf("second wait %s", raw)
	}
}

func TestWaitForMessagesIsCappedPerTenant(t *testing.T) {
	e := setup(t)
	type out struct {
		res *mcp.CallToolResult
		err error
	}
	done := make(chan out, 2)
	for range 2 {
		cs := e.connect(t, "a-read")
		go func() {
			res, err := cs.CallTool(e.ctx, &mcp.CallToolParams{Name: "wait_for_messages", Arguments: map[string]any{"timeout_seconds": 30}})
			done <- out{res, err}
		}()
	}
	// Both waits are running once a third one is refused.
	deadline := time.Now().Add(5 * time.Second)
	for {
		res := call(t, e, e.connect(t, "a-read"), "wait_for_messages", map[string]any{"timeout_seconds": 0})
		if res.IsError && strings.Contains(strings.Join(texts(res), ""), "at most 2") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("third wait was not refused: %v", texts(res))
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Another tenant is not affected.
	if res := call(t, e, e.connect(t, "b-read"), "wait_for_messages", map[string]any{"timeout_seconds": 0}); res.IsError {
		t.Fatalf("tenant B refused: %v", texts(res))
	}
	if err := e.store.StoreMessage(e.ctx, e.a, store.Message{ID: "wake", ChatJID: alice, Sender: "5511999990001", Content: "hi", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		o := <-done
		if o.err != nil || o.res.IsError {
			t.Fatalf("wait: %v %v", o.err, o.res)
		}
	}
	// The slots are free again.
	if res := call(t, e, e.connect(t, "a-read"), "wait_for_messages", map[string]any{"timeout_seconds": 0}); res.IsError {
		t.Fatalf("wait after release: %v", texts(res))
	}
}

func TestWaitForMessagesTimeoutIsCapped(t *testing.T) {
	e := setup(t)
	log := slog.New(slog.DiscardHandler)
	h := hubmcp.NewHandler(hubmcp.Deps{Store: e.store, Bridge: bridge.New(e.store, e.clients, log), Log: log,
		PollInterval: 10 * time.Millisecond, MaxWait: 200 * time.Millisecond})
	e.srv = httptest.NewServer(auth.RequireBearerToken(e.verify, nil)(h))
	t.Cleanup(e.srv.Close)
	start := time.Now()
	res := call(t, e, e.connect(t, "a-read"), "wait_for_messages", map[string]any{"timeout_seconds": 3600})
	if res.IsError || time.Since(start) > 5*time.Second {
		t.Fatalf("capped wait: %v after %s", texts(res), time.Since(start))
	}
}
