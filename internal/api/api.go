// Package api serves the REST API under /v1 for personal API tokens and OAuth access tokens. The
// caller wraps it with the bearer middleware (oauth.Server.Middleware), which puts the verified
// token in the request context. Reads need the wa:read scope; sending needs wa:send.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/bridge"
	"github.com/LeoFalco/hub/internal/oauth"
	"github.com/LeoFalco/hub/internal/ratelimit"
	"github.com/LeoFalco/hub/internal/sessions"
	"github.com/LeoFalco/hub/internal/store"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

// Statuser reports a tenant's session status; *sessions.Manager is one.
type Statuser interface {
	Status(ctx context.Context, tenantID uuid.UUID) (sessions.Status, error)
}

// Deps are what the API reads from and acts through.
type Deps struct {
	Store    *store.Store
	Bridge   *bridge.Service
	Sessions Statuser
	Log      *slog.Logger
}

// NewHandler returns the /v1 handler.
func NewHandler(d Deps) http.Handler {
	if d.Log == nil {
		d.Log = slog.Default()
	}
	a := &api{d}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/chats", a.scoped(oauth.ScopeRead, a.listChats))
	mux.HandleFunc("GET /v1/chats/{jid}/messages", a.scoped(oauth.ScopeRead, a.listMessages))
	mux.HandleFunc("GET /v1/messages/{id}", a.scoped(oauth.ScopeRead, a.getMessage))
	mux.HandleFunc("POST /v1/messages", a.scoped(oauth.ScopeSend, a.sendMessage))
	mux.HandleFunc("GET /v1/session", a.scoped(oauth.ScopeRead, a.session))
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "no such endpoint")
	})
	return mux
}

type api struct{ Deps }

type handler func(w http.ResponseWriter, r *http.Request, tenant uuid.UUID)

// scoped checks the token's tenant and scope before h.
func (a *api) scoped(scope string, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		info := auth.TokenInfoFromContext(r.Context())
		tenant, ok := oauth.TenantID(info)
		if !ok {
			writeError(w, http.StatusUnauthorized, "invalid_token", "the token names no account")
			return
		}
		if !slices.Contains(info.Scopes, scope) {
			writeError(w, http.StatusForbidden, "insufficient_scope", "this endpoint needs the "+scope+" scope")
			return
		}
		h(w, r, tenant)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorBody{code, msg})
}

func (a *api) internal(w http.ResponseWriter, what string, err error) {
	a.Log.Error("api: "+what, "err", err)
	writeError(w, http.StatusInternalServerError, "internal", "something went wrong")
}

func intParam(r *http.Request, name string, def int) (int, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, errors.New(name + " must be a non-negative integer")
	}
	return n, nil
}

func timeParam(r *http.Request, name string) (time.Time, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, errors.New(name + " must be an RFC 3339 time")
	}
	return t, nil
}

// Chat is a chat in the API.
type Chat struct {
	JID             string     `json:"jid"`
	Name            string     `json:"name"`
	LastMessageTime *time.Time `json:"last_message_time,omitempty"`
}

// Message is a message in the API.
type Message struct {
	ID        string     `json:"id"`
	ChatJID   string     `json:"chat_jid"`
	Sender    string     `json:"sender"`
	Content   string     `json:"content"`
	Timestamp time.Time  `json:"timestamp"`
	IsFromMe  bool       `json:"is_from_me"`
	MediaType string     `json:"media_type,omitempty"`
	Filename  string     `json:"filename,omitempty"`
	EditedAt  *time.Time `json:"edited_at,omitempty"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
}

func toMessage(m store.Message) Message {
	return Message{ID: m.ID, ChatJID: m.ChatJID, Sender: m.Sender, Content: m.Content, Timestamp: m.Timestamp,
		IsFromMe: m.IsFromMe, MediaType: m.MediaType, Filename: m.Filename, EditedAt: m.EditedAt, DeletedAt: m.DeletedAt}
}

// GET /v1/chats?query=&limit=&offset=
func (a *api) listChats(w http.ResponseWriter, r *http.Request, tenant uuid.UUID) {
	f := store.ChatFilter{Query: r.URL.Query().Get("query")}
	var err error
	if f.Limit, err = intParam(r, "limit", store.DefaultLimit); err == nil {
		f.Offset, err = intParam(r, "offset", 0)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	chats, err := a.Store.ListChats(r.Context(), tenant, f)
	if err != nil {
		a.internal(w, "list chats", err)
		return
	}
	out := make([]Chat, 0, len(chats))
	for _, c := range chats {
		ch := Chat{JID: c.JID, Name: c.Name}
		if !c.LastMessageTime.IsZero() {
			t := c.LastMessageTime
			ch.LastMessageTime = &t
		}
		out = append(out, ch)
	}
	writeJSON(w, http.StatusOK, map[string]any{"chats": out})
}

// GET /v1/chats/{jid}/messages?limit=&offset=&before=&after=&query=
func (a *api) listMessages(w http.ResponseWriter, r *http.Request, tenant uuid.UUID) {
	f := store.MessageFilter{ChatJID: r.PathValue("jid"), Query: r.URL.Query().Get("query")}
	var err error
	if f.Limit, err = intParam(r, "limit", store.DefaultLimit); err == nil {
		if f.Offset, err = intParam(r, "offset", 0); err == nil {
			if f.Before, err = timeParam(r, "before"); err == nil {
				f.After, err = timeParam(r, "after")
			}
		}
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	msgs, err := a.Store.ListMessages(r.Context(), tenant, f)
	if err != nil {
		a.internal(w, "list messages", err)
		return
	}
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, toMessage(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": out})
}

// GET /v1/messages/{id}?chat=
func (a *api) getMessage(w http.ResponseWriter, r *http.Request, tenant uuid.UUID) {
	m, err := a.Store.FindMessage(r.Context(), tenant, r.PathValue("id"), r.URL.Query().Get("chat"))
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "message not found")
		return
	}
	if err != nil {
		a.internal(w, "get message", err)
		return
	}
	writeJSON(w, http.StatusOK, toMessage(m))
}

// SendBody is the body of POST /v1/messages.
type SendBody struct {
	Recipient string   `json:"recipient"`
	Message   string   `json:"message"`
	ReplyTo   string   `json:"reply_to,omitempty"`
	Mentions  []string `json:"mentions,omitempty"`
}

// POST /v1/messages
func (a *api) sendMessage(w http.ResponseWriter, r *http.Request, tenant uuid.UUID) {
	var body SendBody
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "body must be JSON with recipient and message")
		return
	}
	if strings.TrimSpace(body.Recipient) == "" || body.Message == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "recipient and message are required")
		return
	}
	out, err := a.Bridge.SendMessage(r.Context(), tenant, bridge.SendRequest{Recipient: body.Recipient, Message: body.Message,
		ReplyTo: body.ReplyTo, Mentions: body.Mentions})
	var limit *ratelimit.Error
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": out})
	case errors.As(err, &limit):
		w.Header().Set("Retry-After", limit.RetryAfterSeconds())
		writeError(w, http.StatusTooManyRequests, "rate_limited", limit.Error())
	case errors.Is(err, bridge.ErrNotConnected):
		writeError(w, http.StatusConflict, "not_connected", err.Error())
	case strings.HasPrefix(err.Error(), "invalid ") || strings.Contains(err.Error(), "not found"):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	default:
		writeError(w, http.StatusBadGateway, "send_failed", err.Error())
	}
}

// GET /v1/session
func (a *api) session(w http.ResponseWriter, r *http.Request, tenant uuid.UUID) {
	s, err := a.Sessions.Status(r.Context(), tenant)
	if err != nil {
		a.internal(w, "session status", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": s})
}
