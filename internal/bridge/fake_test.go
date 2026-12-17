package bridge_test

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/LeoFalco/hub/internal/sessions"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// sent is a message the fake client sent.
type sent struct {
	To  types.JID
	Msg *waE2E.Message
}

// fakeWA implements bridge.WhatsApp without a network.
type fakeWA struct {
	mu        sync.Mutex
	device    types.JID
	sent      []sent
	peer      []*waE2E.Message
	reads     [][]types.MessageID
	uploads   [][]byte
	presences []types.Presence
	contacts  map[types.JID]types.ContactInfo
	lids      map[types.JID]types.JID
	groups    map[types.JID]*types.GroupInfo
	media     []byte
	vote      *waE2E.PollVoteMessage
	nextID    int
	// onPeer runs after SendPeerMessage, to answer a history request.
	onPeer func()
}

func newFakeWA(own string) *fakeWA {
	jid := types.NewJID(own, types.DefaultUserServer)
	jid.Device = 3
	return &fakeWA{device: jid, contacts: map[types.JID]types.ContactInfo{}, lids: map[types.JID]types.JID{},
		groups: map[types.JID]*types.GroupInfo{}}
}

func (f *fakeWA) Connect() error { return nil }
func (f *fakeWA) Disconnect()    {}
func (f *fakeWA) PairPhone(context.Context, string, bool, whatsmeow.PairClientType, string) (string, error) {
	return "", nil
}
func (f *fakeWA) IsConnected() bool                             { return true }
func (f *fakeWA) Logout(context.Context) error                  { return nil }
func (f *fakeWA) AddEventHandler(whatsmeow.EventHandler) uint32 { return 0 }
func (f *fakeWA) DeviceID() *types.JID                          { j := f.device; return &j }
func (f *fakeWA) OwnLID() types.JID                             { return types.JID{} }
func (f *fakeWA) SendPresence(_ context.Context, p types.Presence) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.presences = append(f.presences, p)
	return nil
}
func (f *fakeWA) SubscribePresence(context.Context, types.JID) error { return nil }
func (f *fakeWA) SendChatPresence(context.Context, types.JID, types.ChatPresence, types.ChatPresenceMedia) error {
	return nil
}

func (f *fakeWA) Counterpart(_ context.Context, jid types.JID) types.JID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lids[jid.ToNonAD()]
}

func (f *fakeWA) ContactInfo(_ context.Context, jid types.JID) (types.ContactInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.contacts[jid], nil
}

func (f *fakeWA) BuildPollCreation(name string, options []string, selectable int) *waE2E.Message {
	return &waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{Name: proto.String(name)}}
}
func (f *fakeWA) BuildHistorySyncRequest(info *types.MessageInfo, count int) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(fmt.Sprintf("history %s %s %d", info.Chat, info.ID, count))}
}
func (f *fakeWA) BuildEdit(chat types.JID, id types.MessageID, content *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), EditedMessage: content}}
}
func (f *fakeWA) BuildReaction(chat, sender types.JID, id types.MessageID, reaction string) *waE2E.Message {
	return &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String(reaction)}}
}
func (f *fakeWA) BuildRevoke(chat, sender types.JID, id types.MessageID) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_REVOKE.Enum()}}
}
func (f *fakeWA) DecryptPollVote(context.Context, *events.Message) (*waE2E.PollVoteMessage, error) {
	return f.vote, nil
}
func (f *fakeWA) Download(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
	return f.media, nil
}
func (f *fakeWA) GetGroupInfo(_ context.Context, jid types.JID) (*types.GroupInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.groups[jid]; ok {
		return g, nil
	}
	return nil, fmt.Errorf("no group")
}
func (f *fakeWA) IsOnWhatsApp(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	var out []types.IsOnWhatsAppResponse
	for _, p := range phones {
		out = append(out, types.IsOnWhatsAppResponse{Query: p, IsIn: p == "+5511999990001",
			JID: types.NewJID(p[1:], types.DefaultUserServer)})
	}
	return out, nil
}
func (f *fakeWA) MarkRead(_ context.Context, ids []types.MessageID, _ time.Time, _, _ types.JID, _ ...types.ReceiptType) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, ids)
	return nil
}
func (f *fakeWA) SendMediaRetryReceipt(context.Context, *types.MessageInfo, []byte) error { return nil }
func (f *fakeWA) SendPeerMessage(_ context.Context, msg *waE2E.Message) (whatsmeow.SendResponse, error) {
	f.mu.Lock()
	f.peer = append(f.peer, msg)
	onPeer := f.onPeer
	f.mu.Unlock()
	if onPeer != nil {
		go onPeer()
	}
	return whatsmeow.SendResponse{}, nil
}
func (f *fakeWA) SendMessage(_ context.Context, to types.JID, msg *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sent{to, msg})
	f.nextID++
	return whatsmeow.SendResponse{ID: fmt.Sprintf("SENT%d", f.nextID), Timestamp: time.Now().Truncate(time.Microsecond)}, nil
}
func (f *fakeWA) UpdateGroupParticipants(_ context.Context, _ types.JID, jids []types.JID, _ whatsmeow.ParticipantChange) ([]types.GroupParticipant, error) {
	var out []types.GroupParticipant
	for _, j := range jids {
		out = append(out, types.GroupParticipant{JID: j})
	}
	return out, nil
}
func (f *fakeWA) Upload(_ context.Context, data []byte, _ whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, data)
	return whatsmeow.UploadResponse{URL: "https://mmg.whatsapp.net/up", MediaKey: []byte{1}, FileSHA256: []byte{2},
		FileEncSHA256: []byte{3}, FileLength: uint64(len(data))}, nil
}

func (f *fakeWA) sentMessages() []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sent(nil), f.sent...)
}

// clients is a bridge.ClientSource over fixed clients.
type clients map[uuid.UUID]sessions.Client

func (c clients) Client(id uuid.UUID) (sessions.Client, bool) {
	client, ok := c[id]
	return client, ok
}
