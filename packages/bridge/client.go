package main

import (
	"context"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// whatsAppAPI is the part of *whatsmeow.Client that the bridge calls, so tests can replace the network.
type whatsAppAPI interface {
	BuildPollCreation(name string, optionNames []string, selectableOptionCount int) *waE2E.Message
	BuildHistorySyncRequest(lastKnownMessageInfo *types.MessageInfo, count int) *waE2E.Message
	BuildEdit(chat types.JID, id types.MessageID, newContent *waE2E.Message) *waE2E.Message
	BuildReaction(chat, sender types.JID, id types.MessageID, reaction string) *waE2E.Message
	BuildRevoke(chat, sender types.JID, id types.MessageID) *waE2E.Message
	Connect() error
	CreateGroup(ctx context.Context, req whatsmeow.ReqCreateGroup) (*types.GroupInfo, error)
	DecryptPollVote(ctx context.Context, vote *events.Message) (*waE2E.PollVoteMessage, error)
	Disconnect()
	Download(ctx context.Context, msg whatsmeow.DownloadableMessage) ([]byte, error)
	GetGroupInfo(ctx context.Context, jid types.JID) (*types.GroupInfo, error)
	GetGroupInviteLink(ctx context.Context, jid types.JID, reset bool) (string, error)
	GetQRChannel(ctx context.Context) (<-chan whatsmeow.QRChannelItem, error)
	IsConnected() bool
	IsOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error)
	IsLoggedIn() bool
	LeaveGroup(ctx context.Context, jid types.JID) error
	MarkRead(ctx context.Context, ids []types.MessageID, timestamp time.Time, chat, sender types.JID, receiptTypeExtra ...types.ReceiptType) error
	SendChatPresence(ctx context.Context, jid types.JID, state types.ChatPresence, media types.ChatPresenceMedia) error
	SendMediaRetryReceipt(ctx context.Context, message *types.MessageInfo, mediaKey []byte) error
	SendPeerMessage(ctx context.Context, message *waE2E.Message) (whatsmeow.SendResponse, error)
	SendMessage(ctx context.Context, to types.JID, message *waE2E.Message, extra ...whatsmeow.SendRequestExtra) (whatsmeow.SendResponse, error)
	SendPresence(ctx context.Context, state types.Presence) error
	SetGroupPhoto(ctx context.Context, jid types.JID, avatar []byte) (string, error)
	SetGroupTopic(ctx context.Context, jid types.JID, previousID, newID, topic string) error
	SubscribePresence(ctx context.Context, jid types.JID) error
	UpdateGroupParticipants(ctx context.Context, jid types.JID, participantChanges []types.JID, action whatsmeow.ParticipantChange) ([]types.GroupParticipant, error)
	WaitForConnection(timeout time.Duration) bool
	Upload(ctx context.Context, plaintext []byte, appInfo whatsmeow.MediaType) (whatsmeow.UploadResponse, error)
}

// bridgeClient is everything the event handler and the REST routes share: the network calls, the
// session store, which the bridge reads directly, the message store, and what a request waits for
// from an event.
type bridgeClient struct {
	whatsAppAPI
	Store    *store.Device
	Messages *MessageStore
	webhook  webhook

	// historyWaiters maps the chat JID named in a history request, which the phone's answer carries,
	// to its *historyWaiter.
	historyWaiters sync.Map
	// mediaRetryWaiters maps a message ID to the channel that waits for the phone's *events.MediaRetry.
	mediaRetryWaiters sync.Map
	// lastPresence keeps the newest knownPresence per contact JID, because WhatsApp answers a
	// subscription once and later only on change, so a repeated lookup may get no new event.
	lastPresence sync.Map
	// presenceWaiters maps a contact JID to the channel of the lookup waiting for its presence.
	presenceWaiters sync.Map
	// groupInfoTried marks the groups whose name was already requested from the network in this run.
	groupInfoTried sync.Map
}

func newBridgeClient(client *whatsmeow.Client, messages *MessageStore) *bridgeClient {
	return &bridgeClient{whatsAppAPI: client, Store: client.Store, Messages: messages, webhook: webhookFromEnv()}
}
