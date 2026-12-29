// Package bridge connects each tenant's WhatsApp session to its store: it ingests the session's
// events (messages, history, edits, deletes, read receipts, contacts, group names, poll votes) and
// performs the WhatsApp actions the tools call (send, media, reactions, groups, polls, presence,
// history requests). Every method is scoped to one tenant and gets the tenant's client from the
// sessions manager.
package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/LeoFalco/readmark/internal/sessions"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
)

type ClientSource interface {
	Client(tenantID uuid.UUID) (sessions.Client, bool)
}

var ErrNotConnected = errors.New("WhatsApp is not connected for this account: pair the number in the panel")

// InputError is a failure caused by what the caller asked for: a malformed recipient, a message
// that does not exist.
type InputError struct{ error }

func (e *InputError) Unwrap() error { return e.error }

func badInput(format string, a ...any) error { return &InputError{fmt.Errorf(format, a...)} }

// How long a call waits for the phone's answer.
const (
	presenceWait      = 5 * time.Second
	mediaRetryTimeout = 60 * time.Second
)

const MaxFileSize = 16 << 20

type Service struct {
	store   *store.Store
	clients ClientSource
	log     *slog.Logger

	// sendGuard, when set, is asked before every message the tenant's client sends to WhatsApp
	// (text, files, polls, reactions, edits, deletes, forwards); an error refuses the send.
	sendGuard func(ctx context.Context, tenantID uuid.UUID) error

	mu      sync.Mutex
	tenants map[uuid.UUID]*tenantState
}

// SetSendGuard sets the check made before every message a tenant sends (the daily send limit).
// Call it before serving requests.
func (s *Service) SetSendGuard(fn func(ctx context.Context, tenantID uuid.UUID) error) {
	s.sendGuard = fn
}

type guarded struct {
	sessions.Client
	tenant uuid.UUID
	guard  func(ctx context.Context, tenantID uuid.UUID) error
}

func (g guarded) SendMessage(ctx context.Context, to types.JID, msg *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	if err := g.guard(ctx, g.tenant); err != nil {
		return whatsmeow.SendResponse{}, err
	}
	return g.Client.SendMessage(ctx, to, msg, extra...)
}

// tenantState is what a tenant's requests wait for from its events.
type tenantState struct {
	// historyWaiters maps the chat JID named in a history request, which the phone's answer
	// carries, to its *historyWaiter.
	historyWaiters sync.Map
	// mediaRetryWaiters maps a message ID to the channel waiting for the phone's *events.MediaRetry.
	mediaRetryWaiters sync.Map
	// lastPresence keeps the newest knownPresence per contact JID: WhatsApp answers a subscription
	// once and later only on change.
	lastPresence sync.Map
	// presenceWaiters maps a contact JID to the channel of the lookup waiting for its presence.
	presenceWaiters sync.Map
	// groupInfoTried marks the groups whose name was already requested from the network.
	groupInfoTried sync.Map
}

func New(st *store.Store, clients ClientSource, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{store: st, clients: clients, log: log,
		tenants: map[uuid.UUID]*tenantState{}}
}

func (s *Service) state(tenantID uuid.UUID) *tenantState {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.tenants[tenantID]
	if !ok {
		st = &tenantState{}
		s.tenants[tenantID] = st
	}
	return st
}

func (s *Service) forget(tenantID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tenants, tenantID)
}

// session is a tenant's client with its state, for one call.
type session struct {
	*Service
	tenant uuid.UUID
	wa     sessions.Client
	st     *tenantState
}

func (s *Service) session(tenantID uuid.UUID) (*session, error) {
	if tenantID == uuid.Nil {
		return nil, errors.New("missing tenant")
	}
	wa, ok := s.clients.Client(tenantID)
	if !ok || wa.DeviceID() == nil {
		return nil, ErrNotConnected
	}
	if s.sendGuard != nil {
		wa = guarded{Client: wa, tenant: tenantID, guard: s.sendGuard}
	}
	return &session{Service: s, tenant: tenantID, wa: wa, st: s.state(tenantID)}, nil
}

func (ss *session) explain(err error) error {
	var disconnected *whatsmeow.DisconnectedError
	if err != nil && !ss.wa.IsConnected() &&
		(errors.Is(err, whatsmeow.ErrNotConnected) || errors.Is(err, whatsmeow.ErrNotLoggedIn) || errors.As(err, &disconnected)) {
		return fmt.Errorf("not connected to WhatsApp right now (reconnecting): %w", err)
	}
	return err
}

// ownJID is the owner's JID, empty after a logout.
func ownJID(wa sessions.Client) types.JID {
	if id := wa.DeviceID(); id != nil {
		return id.ToNonAD()
	}
	return types.EmptyJID
}

// senderJID returns the full JID of a stored sender, which the store keeps as the user part only.
// The server (@lid or phone number) comes from the session's LID map.
func senderJID(ctx context.Context, wa sessions.Client, sender string, isFromMe bool) types.JID {
	if isFromMe {
		return ownJID(wa)
	}
	lid := types.JID{User: sender, Server: types.HiddenUserServer}
	if !wa.Counterpart(ctx, lid).IsEmpty() {
		return lid
	}
	return types.JID{User: sender, Server: types.DefaultUserServer}
}

// Counterparts returns the other address of a person JID (the phone JID of an @lid and the
// reverse), as far as the tenant's running session knows it.
func (s *Service) Counterparts(ctx context.Context, tenantID uuid.UUID, jid string) []string {
	ss, err := s.session(tenantID)
	if err != nil {
		return nil
	}
	parsed, err := types.ParseJID(jid)
	if err != nil {
		return nil
	}
	if other := ss.wa.Counterpart(ctx, parsed); !other.IsEmpty() {
		return []string{other.String()}
	}
	return nil
}
