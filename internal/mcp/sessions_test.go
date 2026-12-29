package mcp_test

import (
	"encoding/base64"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/bridge"
	readmarkmcp "github.com/LeoFalco/readmark/internal/mcp"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// serve replaces the env's server with a handler built from deps (Store, Bridge and Log are
// filled in).
func (e *env) serve(t *testing.T, deps readmarkmcp.Deps) *readmarkmcp.Handler {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	deps.Store, deps.Bridge, deps.Log = e.store, bridge.New(e.store, e.clients, log), log
	if deps.PollInterval == 0 {
		deps.PollInterval = 10 * time.Millisecond
	}
	h := readmarkmcp.NewHandler(deps)
	e.srv = httptest.NewServer(auth.RequireBearerToken(e.verify, nil)(h))
	t.Cleanup(e.srv.Close)
	return h
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIdleSessionsAreClosed(t *testing.T) {
	e := setup(t)
	h := e.serve(t, readmarkmcp.Deps{SessionIdle: 200 * time.Millisecond})
	cs := e.connect(t, "a-read")
	if _, err := cs.ListTools(e.ctx, nil); err != nil {
		t.Fatal(err)
	}
	if n := h.LiveSessions(); n != 1 {
		t.Fatalf("%d live sessions, want 1", n)
	}
	waitFor(t, "the idle session to close", func() bool { return h.LiveSessions() == 0 })
	if _, err := cs.ListTools(e.ctx, nil); err == nil {
		t.Fatal("a closed session still answers")
	}
}

func TestSessionsAreCappedPerTenant(t *testing.T) {
	e := setup(t)
	h := e.serve(t, readmarkmcp.Deps{MaxSessionsPerTenant: 2})
	var sessions []*mcp.ClientSession
	for range 3 {
		cs := e.connect(t, "a-read")
		if _, err := cs.ListTools(e.ctx, nil); err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, cs)
		time.Sleep(5 * time.Millisecond) // distinct last-use times
	}
	if _, err := sessions[0].ListTools(e.ctx, nil); err == nil {
		t.Fatal("the least recently used session was not closed")
	}
	for i, cs := range sessions[1:] {
		if _, err := cs.ListTools(e.ctx, nil); err != nil {
			t.Fatalf("session %d: %v", i+1, err)
		}
	}
	// Another tenant has its own allowance.
	if _, err := e.connect(t, "b-read").ListTools(e.ctx, nil); err != nil {
		t.Fatal(err)
	}
	if n := h.LiveSessions(); n != 3 {
		t.Fatalf("%d live sessions, want 3", n)
	}
}

func TestSendFileAcceptsLargeFiles(t *testing.T) {
	e := setup(t)
	e.serve(t, readmarkmcp.Deps{})
	data := make([]byte, 5<<20) // 5 MiB: about 6.7 MiB of base64, over the SDK's 4 MiB default
	for i := range data {
		data[i] = byte(i)
	}
	res := call(t, e, e.connect(t, "a-read+send"), "send_file", map[string]any{"recipient": "5511999990001",
		"filename": "big.bin", "content_base64": base64.StdEncoding.EncodeToString(data)})
	if res.IsError || !strings.Contains(strings.Join(texts(res), ""), `"success": true`) {
		t.Fatalf("send_file of 5 MiB: %v", texts(res))
	}
	if n := len(e.wa.SentMessages()); n != 1 {
		t.Fatalf("%d messages sent", n)
	}
}

func TestCloseEndsRunningWaits(t *testing.T) {
	e := setup(t)
	h := e.serve(t, readmarkmcp.Deps{})
	cs := e.connect(t, "a-read")
	done := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(e.ctx, &mcp.CallToolParams{Name: "wait_for_messages", Arguments: map[string]any{"timeout_seconds": 60}})
		done <- err
	}()
	time.Sleep(200 * time.Millisecond) // let the wait start
	start := time.Now()
	h.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("wait_for_messages still running after Close")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("wait ended %s after Close", d)
	}
	if n := h.LiveSessions(); n != 0 {
		t.Fatalf("%d live sessions after Close", n)
	}
}
