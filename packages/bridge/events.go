package main

import (
	"time"

	"github.com/LeoFalco/readmark/packages/whatsapp"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func eventHandler(client *bridgeClient) func(any) {
	return func(evt any) {
		switch v := evt.(type) {
		case *events.Message:
			handleMessage(client, v)
		case *events.MediaRetry:
			deliverMediaRetry(client, v)
		case *events.Presence:
			recordPresence(client, v)
		case *events.HistorySync:
			handleHistorySync(client, v)
		case *events.GroupInfo:
			renameGroup(client.Messages, v)
		case *events.Receipt:
			// A read receipt from the account owner means the owner read the chat on the phone or on another device.
			if v.IsFromMe && (v.Type == types.ReceiptTypeRead || v.Type == types.ReceiptTypeReadSelf) {
				if err := client.Messages.MarkChatRead(v.Chat.String(), v.Timestamp); err != nil {
					appLog.Warnf("Failed to store read receipt: %v", err)
				}
			}
		case *events.Connected:
			appLog.Infof("Connected to WhatsApp")
		case *events.LoggedOut:
			appLog.Warnf("Device logged out, please scan QR code to log in again")
		case *events.Disconnected:
			appLog.Warnf("Disconnected from WhatsApp")
		case *events.KeepAliveTimeout:
			appLog.Warnf("Keepalive timeout (errors: %d)", v.ErrorCount)
		}
	}
}

func newStoredMessage(id, chatJID, sender string, timestamp time.Time, isFromMe bool, msg *waE2E.Message) (m storedMessage, ok bool) {
	m = storedMessage{
		ID: id, ChatJID: chatJID, Sender: sender, Timestamp: timestamp, IsFromMe: isFromMe,
		Content: whatsapp.Text(msg), mediaInfo: whatsapp.MediaOf(msg, timestamp.Local()), ForwardingScore: whatsapp.ForwardingScore(msg),
	}
	return m, m.Content != "" || m.Type != ""
}

func handleMessage(client *bridgeClient, msg *events.Message) {
	// An edit or a delete changes an existing message: it is not a new one and does not move the chat's last message time.
	if pm := msg.Message.GetProtocolMessage(); pm != nil &&
		(pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT || pm.GetType() == waE2E.ProtocolMessage_REVOKE) {
		applyEditOrRevoke(client, msg, pm)
		return
	}

	chatJID := msg.Info.Chat.String()
	name := chatName(client, msg.Info.Chat, "")
	if err := client.Messages.StoreChat(chatJID, name, msg.Info.Timestamp); err != nil {
		appLog.Warnf("Failed to store chat: %v", err)
	}

	if msg.Message.GetPollUpdateMessage() != nil {
		storePollVote(client, msg)
		return
	}

	m, ok := newStoredMessage(msg.Info.ID, chatJID, msg.Info.Sender.User, msg.Info.Timestamp, msg.Info.IsFromMe, msg.Message)
	if !ok {
		return
	}
	if err := putMessage(client.Messages.db, m); err != nil {
		appLog.Warnf("Failed to store message: %v", err)
		return
	}

	client.webhook.send(webhookEvent{
		ID: m.ID, ChatJID: chatJID, ChatName: name,
		SenderJID: msg.Info.Sender.String(), SenderName: msg.Info.PushName,
		Timestamp: m.Timestamp, Content: m.Content, IsFromMe: m.IsFromMe, MediaType: m.Type,
	})

	direction := "←"
	if m.IsFromMe {
		direction = "→"
	}
	media := ""
	if m.Type != "" {
		media = "[" + m.Type + ": " + m.Filename + "] "
	}
	appLog.Infof("[%s] %s %s: %s%d chars", m.Timestamp.Format(time.DateTime), direction, m.Sender, media, len(m.Content))
}
