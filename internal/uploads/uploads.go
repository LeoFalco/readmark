// Package uploads lets a client hand a file to Readmark outside the MCP call that sends it, so the
// file does not travel as base64 through the model: create_upload reserves an upload, the client
// PUTs the file to its URL, and send_file names it. Readmark passes the file straight to WhatsApp's
// media servers and keeps only the reference that WhatsApp returns, in memory, for a few minutes.
package uploads

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/LeoFalco/readmark/internal/bridge"
	"github.com/LeoFalco/readmark/internal/ratelimit"
	"github.com/google/uuid"
)

const (
	// DefaultTTL is how long a reservation waits for its file, and then how long the uploaded
	// file waits for send_file.
	DefaultTTL = 10 * time.Minute
	// DefaultMaxPerTenant caps the reservations and uploaded files a tenant holds at once.
	DefaultMaxPerTenant = 10
)

var (
	ErrNotFound      = errors.New("upload not found or expired: reserve another with create_upload")
	ErrNotUploaded   = errors.New("the file of this upload has not been sent yet: PUT it to the upload URL first")
	ErrTooMany       = errors.New("too many pending uploads: send or let some expire first")
	ErrSending       = errors.New("this upload is being sent by another call")
	errUnauthorized  = errors.New("missing or wrong upload secret")
	errAlreadyFilled = errors.New("this upload already has its file")
	errBusy          = errors.New("this upload is receiving its file")
)

// Reservation is what create_upload answers: where to PUT the file and with which secret.
type Reservation struct {
	ID        string
	Secret    string
	ExpiresAt time.Time
}

type item struct {
	tenant   uuid.UUID
	filename string
	secret   [sha256.Size]byte
	expires  time.Time
	busy     bool
	upload   *bridge.Upload
}

// Store holds the reservations and uploaded files of every tenant in the memory of the process,
// like the rate limits: Readmark runs one instance, and a restart only costs the client a retry.
type Store struct {
	ttl          time.Duration
	maxPerTenant int
	now          func() time.Time

	mu    sync.Mutex
	items map[string]*item
}

func NewStore(ttl time.Duration, maxPerTenant int, now func() time.Time) *Store {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if maxPerTenant <= 0 {
		maxPerTenant = DefaultMaxPerTenant
	}
	if now == nil {
		now = time.Now
	}
	return &Store{ttl: ttl, maxPerTenant: maxPerTenant, now: now, items: map[string]*item{}}
}

// TTL is how long a reservation, and then its uploaded file, lives.
func (s *Store) TTL() time.Duration { return s.ttl }

func randomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Reserve creates an upload for filename, whose extension later decides how it is sent.
func (s *Store) Reserve(tenant uuid.UUID, filename string) (Reservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	s.prune(now)
	held := 0
	for _, it := range s.items {
		if it.tenant == tenant {
			held++
		}
	}
	if held >= s.maxPerTenant {
		return Reservation{}, ErrTooMany
	}
	r := Reservation{ID: randomToken(16), Secret: randomToken(32), ExpiresAt: now.Add(s.ttl)}
	s.items[r.ID] = &item{tenant: tenant, filename: filename, secret: sha256.Sum256([]byte(r.Secret)), expires: r.ExpiresAt}
	return r, nil
}

// Claim hands out the uploaded file of the tenant's upload id to one sender at a time. release
// forgets the upload when sent is true, and otherwise gives it back so the send can be retried.
func (s *Store) Claim(tenant uuid.UUID, id string) (up bridge.Upload, release func(sent bool), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(s.now())
	it, ok := s.items[id]
	switch {
	case !ok || it.tenant != tenant:
		return bridge.Upload{}, nil, ErrNotFound
	case it.upload == nil:
		return bridge.Upload{}, nil, ErrNotUploaded
	case it.busy:
		return bridge.Upload{}, nil, ErrSending
	}
	it.busy = true
	return *it.upload, func(sent bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if sent {
			delete(s.items, id)
		} else {
			it.busy = false
		}
	}, nil
}

// Delete forgets an upload.
func (s *Store) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, id)
}

func (s *Store) prune(now time.Time) {
	for id, it := range s.items {
		if !it.busy && !now.Before(it.expires) {
			delete(s.items, id)
		}
	}
}

// begin checks the secret of a PUT and marks the upload busy, so two PUTs cannot fill it at once.
func (s *Store) begin(id, secret string) (uuid.UUID, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(s.now())
	it, ok := s.items[id]
	if !ok {
		return uuid.Nil, "", ErrNotFound
	}
	sum := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare(sum[:], it.secret[:]) != 1 {
		return uuid.Nil, "", errUnauthorized
	}
	switch {
	case it.upload != nil:
		return uuid.Nil, "", errAlreadyFilled
	case it.busy:
		return uuid.Nil, "", errBusy
	}
	it.busy = true
	return it.tenant, it.filename, nil
}

// finish stores the uploaded file, or with nil lets the client try the PUT again.
func (s *Store) finish(id string, up *bridge.Upload) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.items[id]
	if !ok {
		return time.Time{}
	}
	it.busy = false
	if up != nil {
		it.upload = up
		it.expires = s.now().Add(s.ttl)
	}
	return it.expires
}

// Uploader sends a file to WhatsApp's media servers for a tenant; bridge.Service implements it.
type Uploader interface {
	Upload(ctx context.Context, tenantID uuid.UUID, filename string, data []byte) (bridge.Upload, error)
}

// Handler serves PUT /uploads/{id}. The secret comes in the Authorization header, not in the URL,
// because access logs record URLs.
type Handler struct {
	Store    *Store
	Uploader Uploader
	// Limit, when set, accounts the request to the tenant's request budget.
	Limit func(tenant uuid.UUID) error
	Log   *slog.Logger
}

type errorBody struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code string, err error) {
	writeJSON(w, status, errorBody{code, err.Error()})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || secret == "" {
		writeError(w, http.StatusUnauthorized, "unauthorized", errUnauthorized)
		return
	}
	tenant, filename, err := h.Store.begin(id, secret)
	switch {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err)
		return
	case errors.Is(err, errUnauthorized):
		writeError(w, http.StatusUnauthorized, "unauthorized", err)
		return
	case err != nil:
		writeError(w, http.StatusConflict, "conflict", err)
		return
	}
	var filled *bridge.Upload
	defer func() {
		if filled == nil {
			h.Store.finish(id, nil)
		}
	}()
	if h.Limit != nil {
		var limit *ratelimit.Error
		if err := h.Limit(tenant); errors.As(err, &limit) {
			ratelimit.WriteHTTP(w, limit)
			return
		}
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bridge.MaxFileSize))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", errors.New("the file is larger than 16 MiB"))
		return
	case err != nil:
		writeError(w, http.StatusBadRequest, "invalid_request", errors.New("could not read the file"))
		return
	}
	up, err := h.Uploader.Upload(r.Context(), tenant, filename, data)
	var input *bridge.InputError
	switch {
	case err == nil:
	case errors.Is(err, bridge.ErrNotConnected):
		writeError(w, http.StatusConflict, "not_connected", err)
		return
	case errors.As(err, &input):
		writeError(w, http.StatusBadRequest, "invalid_request", err)
		return
	default:
		if h.Log != nil {
			h.Log.Warn("uploads: upload to WhatsApp failed", "tenant", tenant, "err", err)
		}
		writeError(w, http.StatusBadGateway, "upload_failed", err)
		return
	}
	filled = &up
	expires := h.Store.finish(id, filled)
	writeJSON(w, http.StatusOK, map[string]any{"upload_id": id, "expires_at": expires.UTC().Format(time.RFC3339)})
}
