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

// route registers a POST endpoint. A body that does not decode into T gets 400, and so does one that
// valid rejects, with usage; otherwise fn's answer becomes the result.
func route[T any](mux *http.ServeMux, path, usage string, valid func(T) bool, fn func(context.Context, T) (string, error)) {
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		var req T
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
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

// newRESTHandler builds the API routes behind the token check and the body size limit.
func newRESTHandler(client *bridgeClient, messageStore *MessageStore, token string) http.Handler {
	mux := http.NewServeMux()

	route(mux, "/api/send", "recipient and message or media_path are required",
		func(r sendRequest) bool { return r.Recipient != "" && (r.Message != "" || r.MediaPath != "") },
		func(ctx context.Context, r sendRequest) (string, error) {
			return sendMessage(ctx, client, messageStore, r)
		})
	route(mux, "/api/forward", "POST with message_id, chat_jid and recipient is required",
		func(r forwardRequest) bool { return r.MessageID != "" && r.ChatJID != "" && r.Recipient != "" },
		func(ctx context.Context, r forwardRequest) (string, error) {
			return forwardMessage(ctx, client, messageStore, r)
		})
	route(mux, "/api/download", "POST with message_id and chat_jid is required",
		func(r downloadRequest) bool { return r.MessageID != "" && r.ChatJID != "" },
		func(ctx context.Context, r downloadRequest) (string, error) {
			return downloadMedia(ctx, client, messageStore, r)
		})
	route(mux, "/api/react", "POST with chat_jid and message_id is required",
		func(r reactRequest) bool { return r.ChatJID != "" && r.MessageID != "" },
		func(ctx context.Context, r reactRequest) (string, error) { return react(ctx, client, messageStore, r) })
	route(mux, "/api/edit", "POST with chat_jid, message_id and message is required",
		func(r editRequest) bool { return r.ChatJID != "" && r.MessageID != "" && r.Message != "" },
		func(ctx context.Context, r editRequest) (string, error) {
			return editMessage(ctx, client, messageStore, r)
		})
	route(mux, "/api/delete", "POST with chat_jid and message_id is required",
		func(r messageRef) bool { return r.ChatJID != "" && r.MessageID != "" },
		func(ctx context.Context, r messageRef) (string, error) {
			return deleteMessage(ctx, client, messageStore, r)
		})
	route(mux, "/api/mark_read", "POST with chat_jid is required",
		func(r chatRequest) bool { return r.ChatJID != "" },
		func(ctx context.Context, r chatRequest) (string, error) {
			return markRead(ctx, client, messageStore, r)
		})
	route(mux, "/api/typing", "POST with chat_jid and state (typing, recording or paused) is required",
		func(r typingRequest) bool { _, known := typingMedia[r.State]; return r.ChatJID != "" && known },
		func(ctx context.Context, r typingRequest) (string, error) { return setTyping(ctx, client, r) })
	route(mux, "/api/last_seen", "POST with recipient is required",
		func(r lastSeenRequest) bool { return r.Recipient != "" },
		func(ctx context.Context, r lastSeenRequest) (string, error) { return lastSeen(ctx, client, r) })
	route(mux, "/api/group_add", "POST with group_jid and participants is required",
		func(r groupAddRequest) bool { return r.GroupJID != "" && len(r.Participants) > 0 },
		func(ctx context.Context, r groupAddRequest) (string, error) { return addParticipants(ctx, client, r) })
	route(mux, "/api/group_info", "POST with group_jid is required",
		func(r groupRequest) bool { return r.GroupJID != "" },
		func(ctx context.Context, r groupRequest) (string, error) { return groupInfo(ctx, client, r) })
	route(mux, "/api/poll", "POST with chat_jid, question and 2 to 12 options is required",
		func(r pollRequest) bool {
			return r.ChatJID != "" && r.Question != "" && len(r.Options) >= 2 && len(r.Options) <= 12
		},
		func(ctx context.Context, r pollRequest) (string, error) {
			return sendPoll(ctx, client, messageStore, r)
		})
	route(mux, "/api/poll_votes", "POST with chat_jid or poll_id is required",
		func(r pollVotesRequest) bool { return r.ChatJID != "" || r.PollID != "" },
		func(ctx context.Context, r pollVotesRequest) (string, error) {
			return pollVotes(ctx, client, messageStore, r)
		})
	route(mux, "/api/request_history", "POST with chat_jid is required",
		func(r historyRequest) bool { return r.ChatJID != "" },
		func(ctx context.Context, r historyRequest) (string, error) {
			return requestChatHistory(ctx, client, messageStore, r)
		})
	route(mux, "/api/check_numbers", "POST with phones is required",
		func(r checkNumbersRequest) bool { return len(r.Phones) > 0 },
		func(ctx context.Context, r checkNumbersRequest) (string, error) { return checkNumbers(ctx, client, r) })

	// Connection state, for a supervisor or a person to check that the bridge is up and logged in.
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]bool{
			"connected": client.IsConnected(),
			"logged_in": client.IsLoggedIn(),
		})
	})

	// Everything requires the token except health, which neither exposes nor sends anything.
	protected := requireToken(token, mux.ServeHTTP)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Requests are small JSON (media goes by file path), so 1 MiB is more than enough.
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if r.URL.Path == "/api/health" {
			mux.ServeHTTP(w, r)
			return
		}
		protected(w, r)
	})
}

// startRESTServer returns only after it binds the port. If the port is in use, the bridge exits
// instead of running without an API. Later Serve errors arrive on serveErr.
func startRESTServer(client *bridgeClient, messageStore *MessageStore, port int, serveErr chan<- error) (*http.Server, error) {
	// Bind the port and load the token before building the handler, so a failure here leaves nothing half done.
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
