package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waAdv"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

const (
	ownNumber = "5511000"
	ownLID    = "900"
)

type sentMessage struct {
	to  types.JID
	msg *waE2E.Message
}

type markReadCall struct {
	ids          []types.MessageID
	chat, sender types.JID
}

// fakeAPI records the calls the bridge makes and answers with the configured results.
type fakeAPI struct {
	connected, loggedIn bool
	connectErr          error
	qr                  chan whatsmeow.QRChannelItem
	qrErr               error
	disconnects         int

	uploaded  []whatsmeow.MediaType
	uploadErr error

	sent     []sentMessage
	sendErr  error
	sendResp whatsmeow.SendResponse

	vote    *waE2E.PollVoteMessage
	voteErr error

	onWhatsApp    []types.IsOnWhatsAppResponse
	onWhatsAppErr error
	queried       []string

	groupInfo  *types.GroupInfo
	groupErr   error
	groupCalls int

	markRead    []markReadCall
	markReadErr error

	created     []whatsmeow.ReqCreateGroup
	createErr   error
	added       []types.JID
	addResult   []types.GroupParticipant
	addErr      error
	left        []types.JID
	leaveErr    error
	photo       []byte
	topic       string
	download    func(msg whatsmeow.DownloadableMessage) ([]byte, error)
	retryErr    error
	retryInfo   *types.MessageInfo
	onRetryDone func()

	peerSent     []*waE2E.Message
	onPeerSend   func()
	presences    []types.Presence
	presenceErr  error
	chatStates   []string
	chatStateErr error
	subscribed   []types.JID
	subscribeErr error
	onSubscribe  func(jid types.JID)
}

// BuildHistorySyncRequest uses the real builder, which reads no client state.
func (f *fakeAPI) BuildHistorySyncRequest(info *types.MessageInfo, count int) *waE2E.Message {
	return (&whatsmeow.Client{}).BuildHistorySyncRequest(info, count)
}

func (f *fakeAPI) SendPeerMessage(ctx context.Context, msg *waE2E.Message) (whatsmeow.SendResponse, error) {
	if f.sendErr != nil {
		return whatsmeow.SendResponse{}, f.sendErr
	}
	f.peerSent = append(f.peerSent, msg)
	if f.onPeerSend != nil {
		f.onPeerSend()
	}
	return f.sendResp, nil
}

func (f *fakeAPI) SendChatPresence(ctx context.Context, jid types.JID, state types.ChatPresence, media types.ChatPresenceMedia) error {
	f.chatStates = append(f.chatStates, jid.String()+" "+string(state)+" "+string(media))
	return f.chatStateErr
}

func (f *fakeAPI) SendPresence(ctx context.Context, state types.Presence) error {
	f.presences = append(f.presences, state)
	return f.presenceErr
}

func (f *fakeAPI) SubscribePresence(ctx context.Context, jid types.JID) error {
	f.subscribed = append(f.subscribed, jid)
	if f.subscribeErr == nil && f.onSubscribe != nil {
		f.onSubscribe(jid)
	}
	return f.subscribeErr
}

func (f *fakeAPI) BuildPollCreation(name string, options []string, selectable int) *waE2E.Message {
	return &waE2E.Message{PollCreationMessage: &waE2E.PollCreationMessage{Name: proto.String(name), SelectableOptionsCount: proto.Uint32(uint32(selectable))}}
}

func (f *fakeAPI) BuildReaction(chat, sender types.JID, id types.MessageID, reaction string) *waE2E.Message {
	return &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
		Key:  &waCommon.MessageKey{RemoteJID: proto.String(chat.String()), Participant: proto.String(sender.String()), ID: proto.String(id)},
		Text: proto.String(reaction),
	}}
}

func (f *fakeAPI) BuildEdit(chat types.JID, id types.MessageID, content *waE2E.Message) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: &waCommon.MessageKey{ID: proto.String(id)}, EditedMessage: content,
	}}
}

func (f *fakeAPI) BuildRevoke(chat, sender types.JID, id types.MessageID) *waE2E.Message {
	return &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_REVOKE.Enum(), Key: &waCommon.MessageKey{ID: proto.String(id)},
	}}
}

func (f *fakeAPI) Connect() error { return f.connectErr }

func (f *fakeAPI) DecryptPollVote(ctx context.Context, vote *events.Message) (*waE2E.PollVoteMessage, error) {
	return f.vote, f.voteErr
}

func (f *fakeAPI) Disconnect() { f.disconnects++ }

func (f *fakeAPI) Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error) {
	return f.download(msg)
}

func (f *fakeAPI) GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error) {
	f.groupCalls++
	if f.groupInfo == nil && f.groupErr == nil {
		return nil, errors.New("group not found")
	}
	return f.groupInfo, f.groupErr
}

func (f *fakeAPI) GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error) {
	if f.qrErr != nil {
		return nil, f.qrErr
	}
	return f.qr, nil
}

func (f *fakeAPI) IsConnected() bool { return f.connected }

func (f *fakeAPI) WaitForConnection(timeout time.Duration) bool { return f.connected }

func (f *fakeAPI) IsOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error) {
	f.queried = append(f.queried, phones...)
	return f.onWhatsApp, f.onWhatsAppErr
}

func (f *fakeAPI) IsLoggedIn() bool { return f.loggedIn }

func (f *fakeAPI) MarkRead(ctx context.Context, ids []types.MessageID, ts time.Time, chat, sender types.JID, extra ...types.ReceiptType) error {
	f.markRead = append(f.markRead, markReadCall{ids, chat, sender})
	return f.markReadErr
}

func (f *fakeAPI) SendMediaRetryReceipt(ctx context.Context, info *types.MessageInfo, mediaKey []byte) error {
	f.retryInfo = info
	if f.retryErr == nil && f.onRetryDone != nil {
		f.onRetryDone()
	}
	return f.retryErr
}

func (f *fakeAPI) SendMessage(ctx context.Context, to types.JID, msg *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error) {
	if !f.connected {
		return whatsmeow.SendResponse{}, whatsmeow.ErrNotConnected
	}
	if f.sendErr != nil {
		return whatsmeow.SendResponse{}, f.sendErr
	}
	f.sent = append(f.sent, sentMessage{to, msg})
	return f.sendResp, nil
}

func (f *fakeAPI) CreateGroup(ctx context.Context, req whatsmeow.ReqCreateGroup) (*types.GroupInfo, error) {
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.created = append(f.created, req)
	return &types.GroupInfo{JID: types.NewJID("120-new", types.GroupServer), GroupName: types.GroupName{Name: req.Name}}, nil
}

func (f *fakeAPI) GetGroupInviteLink(ctx context.Context, jid types.JID, reset bool) (string, error) {
	return "https://chat.whatsapp.com/" + jid.User, nil
}

func (f *fakeAPI) SetGroupPhoto(ctx context.Context, jid types.JID, avatar []byte) (string, error) {
	f.photo = avatar
	return "photo-id", nil
}

func (f *fakeAPI) SetGroupTopic(ctx context.Context, jid types.JID, previousID, newID, topic string) error {
	f.topic = topic
	return nil
}

func (f *fakeAPI) LeaveGroup(ctx context.Context, jid types.JID) error {
	if f.leaveErr != nil {
		return f.leaveErr
	}
	f.left = append(f.left, jid)
	return nil
}

func (f *fakeAPI) UpdateGroupParticipants(ctx context.Context, jid types.JID, changes []types.JID, action whatsmeow.ParticipantChange) ([]types.GroupParticipant, error) {
	f.added = append(f.added, changes...)
	return f.addResult, f.addErr
}

func (f *fakeAPI) Upload(ctx context.Context, data []byte, mediaType whatsmeow.MediaType) (whatsmeow.UploadResponse, error) {
	if f.uploadErr != nil {
		return whatsmeow.UploadResponse{}, f.uploadErr
	}
	f.uploaded = append(f.uploaded, mediaType)
	return whatsmeow.UploadResponse{URL: "https://mmg.whatsapp.net/u", DirectPath: "/u", MediaKey: []byte("k"), FileLength: uint64(len(data))}, nil
}

// testAccount has the signature sizes the session database requires to save a paired device.
func testAccount() *waAdv.ADVSignedDeviceIdentity {
	return &waAdv.ADVSignedDeviceIdentity{
		Details: []byte{}, AccountSignature: make([]byte, 64), AccountSignatureKey: make([]byte, 32), DeviceSignature: make([]byte, 64),
	}
}

// newTestDevice returns a paired session store in a temporary SQLite file, with working contact and LID stores.
func newTestDevice(t *testing.T) *store.Device {
	t.Helper()
	ctx := context.Background()
	container, err := sqlstore.New(ctx, "sqlite3", "file:"+filepath.Join(t.TempDir(), "wa.db")+"?_foreign_keys=on", waLog.Noop)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { container.Close() })
	dev := container.NewDevice()
	dev.ID = &types.JID{User: ownNumber, Server: types.DefaultUserServer, Device: 1}
	dev.LID = types.JID{User: ownLID, Server: types.HiddenUserServer, Device: 1}
	dev.Account = testAccount()
	if err := dev.Save(ctx); err != nil {
		t.Fatal(err)
	}
	return dev
}

func newTestClient(t *testing.T) (*bridgeClient, *fakeAPI) {
	t.Helper()
	api := &fakeAPI{connected: true, loggedIn: true}
	return &bridgeClient{whatsAppAPI: api, Store: newTestDevice(t), Messages: newTestStore(t)}, api
}
