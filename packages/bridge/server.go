package main

import (
	"context"
	crand "crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
)

// requestDeadline bounds every request. The MCP server waits longer (httpClient in its bridge.go), so it
// always gets the answer.
const requestDeadline = 3 * time.Minute

// result is the answer of every POST route.
type result struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

func writeResult(w http.ResponseWriter, message string, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		message = err.Error()
		w.WriteHeader(http.StatusInternalServerError)
	}
	json.NewEncoder(w).Encode(result{Success: err == nil, Message: message})
}

// connectionProblem explains why a call to WhatsApp fails now, or returns nil when the bridge is connected.
func connectionProblem(client *bridgeClient) error {
	switch {
	case client.Store.ID == nil:
		return errors.New("the WhatsApp session was logged out: the QR code must be scanned again")
	case !client.IsConnected():
		return errors.New("not connected to WhatsApp right now (reconnecting)")
	}
	return nil
}

// lostConnection tells an error whatsmeow gives because the connection or the session is gone.
func lostConnection(err error) bool {
	var disconnected *whatsmeow.DisconnectedError
	return errors.Is(err, whatsmeow.ErrNotConnected) || errors.Is(err, whatsmeow.ErrNotLoggedIn) || errors.As(err, &disconnected)
}

// route registers a POST endpoint. A body that does not decode into T gets 400, and so does one that
// valid rejects, with usage; otherwise fn's answer becomes the result. Unknown fields are refused, so a
// field the MCP server renames fails loudly instead of being dropped.
func route[T any](mux *http.ServeMux, client *bridgeClient, path, usage string, valid func(T) bool, fn func(context.Context, T) (string, error)) {
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		var req T
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "Invalid request format", http.StatusBadRequest)
			return
		}
		if !valid(req) {
			http.Error(w, usage, http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), requestDeadline)
		defer cancel()
		message, err := fn(ctx, req)
		if problem := connectionProblem(client); problem != nil && lostConnection(err) {
			err = fmt.Errorf("%w: %v", problem, err)
		}
		if err != nil {
			appLog.Warnf("%s failed: %v", path, err)
		}
		writeResult(w, message, err)
	})
}

// requireToken refuses a call without the token from store/api_token. Without it, any local process
// (or a web page, through DNS rebinding) could send messages on behalf of the owner.
func requireToken(token string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

// loadAPIToken reads store/api_token, or creates a new one that only the owner can read.
func loadAPIToken() (string, error) {
	const path = "store/api_token"
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 32)
	if _, err := crand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	return token, os.WriteFile(path, []byte(token), 0600)
}

func newRESTHandler(client *bridgeClient, messageStore *MessageStore, token string) http.Handler {
	mux := http.NewServeMux()

	route(mux, client, "/api/send", "recipient and message or media_path are required",
		func(r sendRequest) bool { return r.Recipient != "" && (r.Message != "" || r.MediaPath != "") },
		func(ctx context.Context, r sendRequest) (string, error) {
			return sendMessage(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/forward", "POST with message_id, chat_jid and recipient is required",
		func(r forwardRequest) bool { return r.MessageID != "" && r.ChatJID != "" && r.Recipient != "" },
		func(ctx context.Context, r forwardRequest) (string, error) {
			return forwardMessage(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/download", "POST with message_id and chat_jid is required",
		func(r messageRef) bool { return r.MessageID != "" && r.ChatJID != "" },
		func(ctx context.Context, r messageRef) (string, error) {
			return downloadMedia(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/react", "POST with chat_jid and message_id is required",
		func(r reactRequest) bool { return r.ChatJID != "" && r.MessageID != "" },
		func(ctx context.Context, r reactRequest) (string, error) { return react(ctx, client, messageStore, r) })
	route(mux, client, "/api/edit", "POST with chat_jid, message_id and message is required",
		func(r editRequest) bool { return r.ChatJID != "" && r.MessageID != "" && r.Message != "" },
		func(ctx context.Context, r editRequest) (string, error) {
			return editMessage(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/delete", "POST with chat_jid and message_id is required",
		func(r messageRef) bool { return r.ChatJID != "" && r.MessageID != "" },
		func(ctx context.Context, r messageRef) (string, error) {
			return deleteMessage(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/mark_read", "POST with chat_jid is required",
		func(r chatRequest) bool { return r.ChatJID != "" },
		func(ctx context.Context, r chatRequest) (string, error) {
			return markRead(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/typing", "POST with chat_jid and state (typing, recording or paused) is required",
		func(r typingRequest) bool { _, known := typingMedia[r.State]; return r.ChatJID != "" && known },
		func(ctx context.Context, r typingRequest) (string, error) { return setTyping(ctx, client, r) })
	route(mux, client, "/api/last_seen", "POST with recipient is required",
		func(r lastSeenRequest) bool { return r.Recipient != "" },
		func(ctx context.Context, r lastSeenRequest) (string, error) { return lastSeen(ctx, client, r) })
	route(mux, client, "/api/group_add", "POST with group_jid and participants is required",
		func(r groupAddRequest) bool { return r.GroupJID != "" && len(r.Participants) > 0 },
		func(ctx context.Context, r groupAddRequest) (string, error) { return addParticipants(ctx, client, r) })
	route(mux, client, "/api/group_info", "POST with group_jid is required",
		func(r groupRequest) bool { return r.GroupJID != "" },
		func(ctx context.Context, r groupRequest) (string, error) { return groupInfo(ctx, client, r) })
	// The send_poll description in packages/mcp/descriptions.go states the same limit.
	route(mux, client, "/api/poll", "POST with chat_jid, question and 2 to 12 options is required",
		func(r pollRequest) bool {
			return r.ChatJID != "" && r.Question != "" && len(r.Options) >= 2 && len(r.Options) <= 12
		},
		func(ctx context.Context, r pollRequest) (string, error) {
			return sendPoll(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/poll_votes", "POST with chat_jid or poll_id is required",
		func(r pollVotesRequest) bool { return r.ChatJID != "" || r.PollID != "" },
		func(ctx context.Context, r pollVotesRequest) (string, error) {
			return pollVotes(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/request_history", "POST with chat_jid is required",
		func(r historyRequest) bool { return r.ChatJID != "" },
		func(ctx context.Context, r historyRequest) (string, error) {
			return requestChatHistory(ctx, client, messageStore, r)
		})
	route(mux, client, "/api/check_numbers", "POST with phones is required",
		func(r checkNumbersRequest) bool { return len(r.Phones) > 0 },
		func(ctx context.Context, r checkNumbersRequest) (string, error) { return checkNumbers(ctx, client, r) })

	// Everything requires the token except health, which neither exposes nor sends anything.
	root := http.NewServeMux()
	root.Handle("/", requireToken(token, mux.ServeHTTP))
	// Connection state, for a supervisor or a person to check that the bridge is up and logged in.
	root.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{
			"connected": client.IsConnected(),
			"logged_in": client.IsLoggedIn(),
		})
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Requests are small JSON (media goes by file path), so 1 MiB is more than enough.
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		root.ServeHTTP(w, r)
	})
}

// startRESTServer returns only after it binds the port. If the port is in use, the bridge exits
// instead of running without an API. Later Serve errors arrive on serveErr.
func startRESTServer(client *bridgeClient, messageStore *MessageStore, port int, serveErr chan<- error) (*http.Server, error) {
	serverAddr := fmt.Sprintf("127.0.0.1:%d", port)
	ln, err := net.Listen("tcp", serverAddr)
	if err != nil {
		return nil, fmt.Errorf("failed to listen on %s: %w", serverAddr, err)
	}
	token, err := loadAPIToken()
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("failed to load API token: %w", err)
	}
	appLog.Infof("REST API server listening on %s", serverAddr)

	// No WriteTimeout: media sends and downloads can take minutes and have their own deadlines.
	srv := &http.Server{
		Handler:           newRESTHandler(client, messageStore, token),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()
	return srv, nil
}
