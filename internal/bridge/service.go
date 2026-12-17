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
	"strings"
	"sync"
	"time"

	"github.com/LeoFalco/hub/internal/sessions"
	"github.com/LeoFalco/hub/internal/store"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// WhatsApp is the part of a tenant's client the bridge calls: *whatsmeow.Client plus the device
// store lookups that sessions adds. Tests replace it.
type WhatsApp interface {
	sessions.Client
	BuildPollCreation(name string, optionNames []string, selectableOptionCount int) *waE2E.Message
	BuildHistorySyncRequest(lastKnownMessageInfo *types.MessageInfo, count int) *waE2E.Message
	BuildEdit(chat types.JID, id types.MessageID, newContent *waE2E.Message) *waE2E.Message
	BuildReaction(chat, sender types.JID, id types.MessageID, reaction string) *waE2E.Message
	BuildRevoke(chat, sender types.JID, id types.MessageID) *waE2E.Message
	DecryptPollVote(ctx context.Context, vote *events.Message) (*waE2E.PollVoteMessage, error)
	Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error)
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
	IsOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error)
	MarkRead(ctx context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID, receiptTypeExtra ...types.ReceiptType) error
	SendChatPresence(ctx context.Context, jid types.JID, state types.ChatPresence, media types.ChatPresenceMedia) error
	SendMediaRetryReceipt(ctx context.Context, message *types.MessageInfo, mediaKey []byte) error
	SendPeerMessage(ctx context.Context, message *waE2E.Message) (whatsmeow.SendResponse, error)
	SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error)
	SendPresence(ctx context.Context, state types.Presence) error
	SubscribePresence(ctx context.Context, jid types.JID) error
	UpdateGroupParticipants(ctx context.Context, jid types.JID, participantChanges []types.JID, action whatsmeow.ParticipantChange) ([]types.GroupParticipant, error)
	Upload(ctx context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
	// OwnLID is the LID of the paired account.
	OwnLID() types.JID
	// Counterpart is the other address (LID or phone number JID) of an account, empty if unknown.
	Counterpart(ctx context.Context, jid types.JID) types.JID
	// ContactInfo is the address book entry of a JID.
	ContactInfo(ctx context.Context, jid types.JID) (types.ContactInfo, error)
}

// ClientSource gives the running client of a tenant; *sessions.Manager is one.
type ClientSource interface {
	Client(tenantID uuid.UUID) (sessions.Client, bool)
}

// ErrNotConnected is returned when the tenant has no running WhatsApp session.
var ErrNotConnected = errors.New("WhatsApp is not connected for this account: pair the number in the panel")

const (
	// HistoryAnswerTimeout is how long a history request waits for the phone.
	HistoryAnswerTimeout = 45 * time.Second
	// DefaultHistoryCount is the count whatsmeow recommends per history request.
	DefaultHistoryCount = 50

	// How long after sending WhatsApp still applies an edit and a delete for everyone.
	EditWindow   = 15 * time.Minute
	DeleteWindow = 60 * time.Hour

	// WhatsApp's limits for a poll.
	MinPollOptions = 2
	MaxPollOptions = 12

	// MaxFileSize caps a file sent or downloaded through the hub.
	MaxFileSize = 16 << 20
)

// Typing states of SetTyping.
const (
	TypingText   = "typing"
	TypingAudio  = "recording"
	TypingPaused = "paused"
)

// TypingStates lists the states SetTyping accepts.
var TypingStates = []string{TypingText, TypingAudio, TypingPaused}

// Service is the bridge of every tenant.
type Service struct {
	store   *store.Store
	clients ClientSource
	log     *slog.Logger

	// Waits are variables so tests can shorten them.
	historyTimeout    time.Duration
	presenceWait      time.Duration
	mediaRetryTimeout time.Duration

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

// Forget drops what the service keeps in memory for a tenant (after the account is deleted).
func (s *Service) Forget(tenantID uuid.UUID) { s.forget(tenantID) }

// guarded is a tenant's client whose sends pass the service's send guard first.
type guarded struct {
	WhatsApp
	tenant uuid.UUID
	guard  func(ctx context.Context, tenantID uuid.UUID) error
}

func (g guarded) SendMessage(ctx context.Context, to types.JID, msg *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	if err := g.guard(ctx, g.tenant); err != nil {
		return whatsmeow.SendResponse{}, err
	}
	return g.WhatsApp.SendMessage(ctx, to, msg, extra...)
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

// New returns the bridge service. log defaults to slog.Default().
func New(st *store.Store, clients ClientSource, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{store: st, clients: clients, log: log,
		historyTimeout: HistoryAnswerTimeout, presenceWait: 5 * time.Second, mediaRetryTimeout: 60 * time.Second,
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
	wa     WhatsApp
	st     *tenantState
}

func (s *Service) session(tenantID uuid.UUID) (*session, error) {
	if tenantID == uuid.Nil {
		return nil, errors.New("missing tenant")
	}
	c, ok := s.clients.Client(tenantID)
	if !ok {
		return nil, ErrNotConnected
	}
	wa, ok := c.(WhatsApp)
	if !ok {
		return nil, fmt.Errorf("bridge: client of type %T lacks the WhatsApp calls", c)
	}
	if wa.DeviceID() == nil {
		return nil, ErrNotConnected
	}
	if s.sendGuard != nil {
		wa = guarded{WhatsApp: wa, tenant: tenantID, guard: s.sendGuard}
	}
	return &session{Service: s, tenant: tenantID, wa: wa, st: s.state(tenantID)}, nil
}

// connectionProblem explains a failure caused by a lost connection.
func (ss *session) explain(err error) error {
	var disconnected *whatsmeow.DisconnectedError
	if err != nil && !ss.wa.IsConnected() &&
		(errors.Is(err, whatsmeow.ErrNotConnected) || errors.Is(err, whatsmeow.ErrNotLoggedIn) || errors.As(err, &disconnected)) {
		return fmt.Errorf("not connected to WhatsApp right now (reconnecting): %w", err)
	}
	return err
}

// toJID accepts a full JID or only a phone number.
func toJID(recipient string) (types.JID, error) {
	if strings.Contains(recipient, "@") {
		return types.ParseJID(recipient)
	}
	if recipient == "" || strings.Trim(recipient, "0123456789") != "" {
		return types.JID{}, errors.New("use a phone number with the country code (digits only) or a JID")
	}
	return types.JID{User: recipient, Server: types.DefaultUserServer}, nil
}

func parseChatJID(s string) (types.JID, error) {
	jid, err := types.ParseJID(s)
	if err == nil && jid.User == "" {
		err = errors.New("missing user")
	}
	return jid, err
}

func parseGroupJID(s string) (types.JID, error) {
	jid, err := parseChatJID(s)
	if err == nil && jid.Server != types.GroupServer {
		err = errors.New("not a group JID")
	}
	return jid, err
}

// ownJID is the owner's JID, empty after a logout.
func ownJID(wa WhatsApp) types.JID {
	if id := wa.DeviceID(); id != nil {
		return id.ToNonAD()
	}
	return types.EmptyJID
}

// senderJID returns the full JID of a stored sender, which the store keeps as the user part only.
// The server (@lid or phone number) comes from the session's LID map.
func senderJID(ctx context.Context, wa WhatsApp, sender string, isFromMe bool) types.JID {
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
