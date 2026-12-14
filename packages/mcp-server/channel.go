// Claude Code channel: pushes new incoming messages of the watched chats to the session as channel events.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// channelTransport keeps the connection the SDK opens, because the SDK has no public way to send
// a notification outside the MCP spec such as notifications/claude/channel.
type channelTransport struct {
	mcp.Transport
	mu   sync.Mutex
	conn mcp.Connection
}

func (t *channelTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	t.mu.Lock()
	t.conn = conn
	t.mu.Unlock()
	return conn, err
}

// notify writes a JSON-RPC notification; Connection.Write is safe for concurrent use.
func (t *channelTransport) notify(ctx context.Context, method string, params any) error {
	t.mu.Lock()
	conn := t.conn
	t.mu.Unlock()
	if conn == nil {
		return errors.New("no client connected")
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return conn.Write(ctx, &jsonrpc.Request{Method: method, Params: raw})
}

type channelEvent struct {
	Content string            `json:"content"`
	Meta    map[string]string `json:"meta"`
}

func channelNotification(m Message) channelEvent {
	content := m.Content
	if content == "" {
		mediaType := "None"
		if m.MediaType != nil {
			mediaType = *m.MediaType
		}
		content = "[" + mediaType + "]"
	}
	name := ""
	if m.SenderName != nil {
		name = *m.SenderName
	}
	return channelEvent{Content: content, Meta: map[string]string{
		"chat_jid":    m.ChatJID,
		"chat_name":   m.ChatName,
		"sender":      m.Sender,
		"sender_name": name,
		"message_id":  m.ID,
		"timestamp":   m.Timestamp.String(),
	}}
}

type channelWatcher struct {
	send     func(ctx context.Context, method string, params any) error
	interval time.Duration

	mu       sync.Mutex
	cancel   context.CancelFunc
	done     chan struct{}
	chatJIDs []string
}

// watch starts following these chats, replacing any earlier watch.
func (w *channelWatcher) watch(chatJIDs []string) {
	w.unwatch()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	w.mu.Lock()
	w.cancel, w.done, w.chatJIDs = cancel, done, chatJIDs
	w.mu.Unlock()
	cursor := startCursor()
	go func() {
		defer close(done)
		w.run(ctx, chatJIDs, cursor)
	}()
}

// unwatch returns once the watcher has stopped, so no event follows it.
func (w *channelWatcher) unwatch() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cancel != nil {
		w.cancel()
		<-w.done
		w.cancel = nil
	}
	w.chatJIDs = nil
}

func (w *channelWatcher) run(ctx context.Context, chatJIDs []string, cursor string) {
	for {
		found, next, err := fetchNewMessages(chatJIDs, cursor)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Channel watcher error: %v\n", err)
		}
		cursor = next
		for _, m := range found {
			if err := w.send(ctx, "notifications/claude/channel", channelNotification(m)); err != nil {
				fmt.Fprintf(os.Stderr, "Channel watcher could not deliver %s: %v\n", m.ID, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(w.interval):
		}
	}
}

func watchChats(w *channelWatcher, chatJIDs []string) WatchResult {
	if len(chatJIDs) == 0 {
		return WatchResult{Message: "chat_jids must not be empty"}
	}
	w.watch(chatJIDs)
	return WatchResult{Success: true, Watching: chatJIDs,
		Note: "Events only reach Claude Code started with --dangerously-load-development-channels server:whatsapp; " +
			"otherwise run `whatsapp-mcp-server watch` in the background or use wait_for_messages."}
}
