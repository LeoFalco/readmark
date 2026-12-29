// Package bridgetest has a fake WhatsApp client for tests of the bridge and its callers.
package bridgetest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/LeoFalco/readmark/internal/sessions"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

type Sent struct {
	To  types.JID
	Msg *waE2E.Message
}

// Fake implements sessions.Client without a network.
type Fake struct {
	mu       sync.Mutex
	Device   types.JID
	Sent     []Sent
	Reads    [][]types.MessageID
	Uploads  [][]byte
	Contacts map[types.JID]types.ContactInfo
	LIDs     map[types.JID]types.JID
	Groups   map[types.JID]*types.GroupInfo
	Left     []types.JID
	Photos   map[types.JID][]byte
	Topics   map[types.JID]string
	// Media is what Download returns; Vote is what DecryptPollVote returns.
	Media  []byte
	Vote   *waE2E.PollVoteMessage
	NextID int
	// OnPeer runs after SendPeerMessage, to answer a history request.
	OnPeer func()
}

// NewFake returns a client paired as the phone number own.
func NewFake(own string) *Fake {
	jid := types.NewJID(own, types.DefaultUserServer)
	jid.Device = 3
	return &Fake{Device: jid, Contacts: map[types.JID]types.ContactInfo{}, LIDs: map[types.JID]types.JID{},
		Groups: map[types.JID]*types.GroupInfo{}}
}

func (f *Fake) Connect() error { return nil }
func (f *Fake) Disconnect()    {}
func (f *Fake) PairPhone(context.Context, string, bool, whatsmeow.PairClientType, string) (string, error) {
	return "", nil
}
func (f *Fake) IsConnected() bool                                  { return true }
func (f *Fake) Logout(context.Context) error                       { return nil }
func (f *Fake) AddEventHandler(whatsmeow.EventHandler) uint32      { return 0 }
func (f *Fake) DeviceID() *types.JID                               { j := f.Device; return &j }
func (f *Fake) OwnLID() types.JID                                  { return types.JID{} }
func (f *Fake) SendPresence(context.Context, types.Presence) error { return nil }
func (f *Fake) SubscribePresence(context.Context, types.JID) error { return nil }
func (f *Fake) SendChatPresence(context.Context, types.JID, types.ChatPresence, types.ChatPresenceMedia) error {
	return nil
}

func (f *Fake) Counterpart(_ context.Context, jid types.JID) types.JID {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.LIDs[jid.ToNonAD()]
}

func (f *Fake) ContactInfo(_ context.Context, jid types.JID) (types.ContactInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Contacts[jid], nil
}

func (f *Fake) BuildPollCreation(name string, options []string, selectable int) *waE2E.Message {
	return &waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{Name: proto.String(name)}}
}
func (f *Fake) BuildHistorySyncRequest(info *types.MessageInfo, count int) *waE2E.Message {
	return &waE2E.Message{Conversation: proto.String(fmt.Sprintf("history %s %s %d", info.Chat, info.ID, count))}
}
func (f *Fake) BuildEdit(chat types.JID, id types.MessageID, content *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), EditedMessage: content}}
}
func (f *Fake) BuildReaction(chat, sender types.JID, id types.MessageID, reaction string) *waE2E.Message {
	return &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Text: proto.String(reaction)}}
}
func (f *Fake) BuildRevoke(chat, sender types.JID, id types.MessageID) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_REVOKE.Enum()}}
}
func (f *Fake) DecryptPollVote(context.Context, *events.Message) (*waE2E.PollVoteMessage, error) {
	return f.Vote, nil
}
func (f *Fake) Download(context.Context, whatsmeow.DownloadableMessage) ([]byte, error) {
	return f.Media, nil
}
func (f *Fake) GetGroupInfo(_ context.Context, jid types.JID) (*types.GroupInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.Groups[jid]; ok {
		return g, nil
	}
	return nil, fmt.Errorf("no group")
}
func (f *Fake) IsOnWhatsApp(_ context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	var out []types.IsOnWhatsAppResponse
	for _, p := range phones {
		out = append(out, types.IsOnWhatsAppResponse{Query: p, IsIn: p == "+5511999990001",
			JID: types.NewJID(p[1:], types.DefaultUserServer)})
	}
	return out, nil
}
func (f *Fake) MarkRead(_ context.Context, ids []types.MessageID, _ time.Time, _, _ types.JID, _ ...types.ReceiptType) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Reads = append(f.Reads, ids)
	return nil
}
func (f *Fake) SendMediaRetryReceipt(context.Context, *types.MessageInfo, []byte) error { return nil }
func (f *Fake) SendPeerMessage(context.Context, *waE2E.Message) (whatsmeow.SendResponse, error) {
	f.mu.Lock()
	onPeer := f.OnPeer
	f.mu.Unlock()
	if onPeer != nil {
		go onPeer()
	}
	return whatsmeow.SendResponse{}, nil
}
func (f *Fake) SendMessage(_ context.Context, to types.JID, msg *waE2E.Message, _ ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Sent = append(f.Sent, Sent{to, msg})
	f.NextID++
	return whatsmeow.SendResponse{ID: fmt.Sprintf("SENT%d", f.NextID), Timestamp: time.Now().Truncate(time.Microsecond)}, nil
}

// CreateGroup registers the group in Groups under a new JID, with every participant added.
func (f *Fake) CreateGroup(_ context.Context, req whatsmeow.ReqCreateGroup) (*types.GroupInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.NextID++
	info := &types.GroupInfo{JID: types.NewJID(fmt.Sprintf("120%d", f.NextID), types.GroupServer), GroupName: types.GroupName{Name: req.Name}}
	for _, j := range req.Participants {
		info.Participants = append(info.Participants, types.GroupParticipant{JID: j})
	}
	if f.Groups == nil {
		f.Groups = map[types.JID]*types.GroupInfo{}
	}
	f.Groups[info.JID] = info
	return info, nil
}

// GetGroupInviteLink answers a link made from the group JID, with a different one after a reset.
func (f *Fake) GetGroupInviteLink(_ context.Context, jid types.JID, reset bool) (string, error) {
	if reset {
		return "https://chat.whatsapp.com/new-" + jid.User, nil
	}
	return "https://chat.whatsapp.com/" + jid.User, nil
}

// SetGroupTopic records the description in Topics by group.
func (f *Fake) SetGroupTopic(_ context.Context, jid types.JID, _, _, topic string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Topics == nil {
		f.Topics = map[types.JID]string{}
	}
	f.Topics[jid] = topic
	return nil
}

// SetGroupPhoto records the photo in Photos by group.
func (f *Fake) SetGroupPhoto(_ context.Context, jid types.JID, avatar []byte) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Photos == nil {
		f.Photos = map[types.JID][]byte{}
	}
	f.Photos[jid] = avatar
	return "photo-id", nil
}
func (f *Fake) LeaveGroup(_ context.Context, jid types.JID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Left = append(f.Left, jid)
	return nil
}
func (f *Fake) UpdateGroupParticipants(_ context.Context, _ types.JID, jids []types.JID, _ whatsmeow.ParticipantChange) ([]types.GroupParticipant, error) {
	var out []types.GroupParticipant
	for _, j := range jids {
		out = append(out, types.GroupParticipant{JID: j})
	}
	return out, nil
}
func (f *Fake) Upload(_ context.Context, data []byte, _ whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Uploads = append(f.Uploads, data)
	return whatsmeow.UploadResponse{URL: "https://mmg.whatsapp.net/up", MediaKey: []byte{1}, FileSHA256: []byte{2},
		FileEncSHA256: []byte{3}, FileLength: uint64(len(data))}, nil
}

func (f *Fake) SentMessages() []Sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Sent(nil), f.Sent...)
}

type Clients map[uuid.UUID]sessions.Client

func (c Clients) Client(id uuid.UUID) (sessions.Client, bool) {
	client, ok := c[id]
	return client, ok
}
