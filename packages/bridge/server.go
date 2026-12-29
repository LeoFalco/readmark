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
	"slices"
	"strings"
	"time"

	"github.com/LeoFalco/readmark/packages/bridgeapi"
	"github.com/LeoFalco/readmark/packages/whatsapp"
	"go.mau.fi/whatsmeow"
)

func writeResult(w http.ResponseWriter, message string, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		message = err.Error()
		w.WriteHeader(http.StatusInternalServerError)
	}
	json.NewEncoder(w).Encode(bridgeapi.Result{Success: err == nil, Message: message})
}

func connectionProblem(client *bridgeClient) error {
	switch {
	case client.Store.ID == nil:
		return errors.New("the WhatsApp session was logged out: the QR code must be scanned again")
	case !client.IsConnected():
		return errors.New("not connected to WhatsApp right now (reconnecting)")
	}
	return nil
}

func lostConnection(err error) bool {
	var disconnected *whatsmeow.DisconnectedError
	return errors.Is(err, whatsmeow.ErrNotConnected) || errors.Is(err, whatsmeow.ErrNotLoggedIn) || errors.As(err, &disconnected)
}

// route registers a POST endpoint. A body that does not decode into T gets 400, and so does one that
// valid rejects, with usage; otherwise fn's answer becomes the result. Unknown fields are refused, so a
// misspelled field fails loudly instead of being dropped.
func route[T any](mux *http.ServeMux, client *bridgeClient, name bridgeapi.Route[T], usage string, valid func(T) bool, fn func(context.Context, *bridgeClient, T) (string, error)) {
	path := name.Path()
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
		ctx, cancel := context.WithTimeout(r.Context(), bridgeapi.RequestDeadline)
		defer cancel()
		message, err := fn(ctx, client, req)
		if problem := connectionProblem(client); problem != nil && lostConnection(err) {
			err = fmt.Errorf("%w: %v", problem, err)
		}
		if err != nil {
			appLog.Warnf("%s failed: %v", path, err)
		}
		writeResult(w, message, err)
	})
}

// requireToken refuses a call without the token. Without it, any local process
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

func loadAPIToken() (string, error) {
	if b, err := os.ReadFile(bridgeapi.TokenFile); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		return strings.TrimSpace(string(b)), nil
	}
	buf := make([]byte, 32)
	if _, err := crand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	return token, os.WriteFile(bridgeapi.TokenFile, []byte(token), 0600)
}

func newRESTHandler(client *bridgeClient, token string) http.Handler {
	mux := http.NewServeMux()

	route(mux, client, bridgeapi.Send, "POST with recipient and message is required",
		func(r bridgeapi.SendRequest) bool { return r.Recipient != "" && r.Message != "" }, sendMessage)
	route(mux, client, bridgeapi.SendFile, "POST with recipient and media_path is required",
		func(r bridgeapi.SendFileRequest) bool { return r.Recipient != "" && r.MediaPath != "" }, sendFile)
	route(mux, client, bridgeapi.Forward, "POST with message_id, chat_jid and recipient is required",
		func(r bridgeapi.ForwardRequest) bool {
			return r.MessageID != "" && r.ChatJID != "" && r.Recipient != ""
		}, forwardMessage)
	route(mux, client, bridgeapi.Download, "POST with message_id and chat_jid is required",
		func(r bridgeapi.MessageRef) bool { return r.MessageID != "" && r.ChatJID != "" }, downloadMedia)
	route(mux, client, bridgeapi.React, "POST with chat_jid and message_id is required",
		func(r bridgeapi.ReactRequest) bool { return r.ChatJID != "" && r.MessageID != "" }, react)
	route(mux, client, bridgeapi.Edit, "POST with chat_jid, message_id and message is required",
		func(r bridgeapi.EditRequest) bool { return r.ChatJID != "" && r.MessageID != "" && r.Message != "" }, editMessage)
	route(mux, client, bridgeapi.Delete, "POST with chat_jid and message_id is required",
		func(r bridgeapi.MessageRef) bool { return r.ChatJID != "" && r.MessageID != "" }, deleteMessage)
	route(mux, client, bridgeapi.MarkRead, "POST with chat_jid is required",
		func(r bridgeapi.ChatRequest) bool { return r.ChatJID != "" }, markRead)
	route(mux, client, bridgeapi.Typing, "POST with chat_jid and state ("+strings.Join(whatsapp.TypingStates, ", ")+") is required",
		func(r bridgeapi.TypingRequest) bool {
			return r.ChatJID != "" && slices.Contains(whatsapp.TypingStates, r.State)
		}, setTyping)
	route(mux, client, bridgeapi.LastSeen, "POST with recipient is required",
		func(r bridgeapi.LastSeenRequest) bool { return r.Recipient != "" }, lastSeen)
	route(mux, client, bridgeapi.GroupCreate, "POST with name and participants is required",
		func(r bridgeapi.GroupCreateRequest) bool { return r.Name != "" && len(r.Participants) > 0 }, createGroup)
	route(mux, client, bridgeapi.GroupAdd, "POST with group_jid and participants is required",
		func(r bridgeapi.GroupAddRequest) bool { return r.GroupJID != "" && len(r.Participants) > 0 }, addParticipants)
	route(mux, client, bridgeapi.GroupLeave, "POST with group_jid is required",
		func(r bridgeapi.GroupRequest) bool { return r.GroupJID != "" }, leaveGroup)
	route(mux, client, bridgeapi.GroupInvite, "POST with group_jid is required",
		func(r bridgeapi.GroupInviteRequest) bool { return r.GroupJID != "" }, inviteLink)
	route(mux, client, bridgeapi.GroupPhoto, "POST with group_jid and photo_base64 is required",
		func(r bridgeapi.GroupPhotoRequest) bool { return r.GroupJID != "" && r.PhotoBase64 != "" }, setPhoto)
	route(mux, client, bridgeapi.GroupDescription, "POST with group_jid is required",
		func(r bridgeapi.GroupDescriptionRequest) bool { return r.GroupJID != "" }, setDescription)
	route(mux, client, bridgeapi.GroupInfo, "POST with group_jid is required",
		func(r bridgeapi.GroupRequest) bool { return r.GroupJID != "" }, groupInfo)
	route(mux, client, bridgeapi.Poll,
		fmt.Sprintf("POST with chat_jid, question and %d to %d options is required", whatsapp.MinPollOptions, whatsapp.MaxPollOptions),
		func(r bridgeapi.PollRequest) bool {
			return r.ChatJID != "" && r.Question != "" && len(r.Options) >= whatsapp.MinPollOptions && len(r.Options) <= whatsapp.MaxPollOptions
		}, sendPoll)
	route(mux, client, bridgeapi.PollVotes, "POST with chat_jid or poll_id is required",
		func(r bridgeapi.PollVotesRequest) bool { return r.ChatJID != "" || r.PollID != "" }, pollVotes)
	route(mux, client, bridgeapi.RequestHistory, "POST with chat_jid is required",
		func(r bridgeapi.HistoryRequest) bool { return r.ChatJID != "" }, requestChatHistory)
	route(mux, client, bridgeapi.CheckNumbers, "POST with phones is required",
		func(r bridgeapi.CheckNumbersRequest) bool { return len(r.Phones) > 0 }, checkNumbers)

	// Everything requires the token except health, which neither exposes nor sends anything.
	root := http.NewServeMux()
	root.Handle("/", requireToken(token, mux.ServeHTTP))
	// Connection state, for a supervisor or a person to check that the bridge is up and logged in.
	// update-bridge.sh greps the answer for "connected":true.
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
func startRESTServer(client *bridgeClient, serverAddr string, serveErr chan<- error) (*http.Server, error) {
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
		Handler:           newRESTHandler(client, token),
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
