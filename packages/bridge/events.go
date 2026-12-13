package main

import (
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func eventHandler(client *bridgeClient, messageStore *MessageStore) func(any) {
	return func(evt any) {
		switch v := evt.(type) {
		case *events.Message:
			handleMessage(client, messageStore, v)
		case *events.MediaRetry:
			deliverMediaRetry(v)
		case *events.Presence:
			recordPresence(v)
		case *events.HistorySync:
			handleHistorySync(client, messageStore, v)
		case *events.GroupInfo:
			if v.Name != nil {
				if _, err := messageStore.db.Exec("UPDATE chats SET name = ? WHERE jid = ?", v.Name.Name, v.JID.String()); err != nil {
					appLog.Warnf("Failed to update group name: %v", err)
				}
			}
		case *events.Receipt:
			// A read receipt from the account owner means the owner read the chat on the phone or on another device.
			if v.IsFromMe && (v.Type == types.ReceiptTypeRead || v.Type == types.ReceiptTypeReadSelf) {
				if err := messageStore.MarkChatRead(v.Chat.String(), v.Timestamp); err != nil {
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

func extractTextContent(msg *waE2E.Message) string {
	switch {
	case msg == nil:
		return ""
	case msg.GetConversation() != "":
		return msg.GetConversation()
	case msg.GetExtendedTextMessage() != nil:
		return msg.GetExtendedTextMessage().GetText()
	case msg.GetImageMessage() != nil:
		return msg.GetImageMessage().GetCaption()
	case msg.GetVideoMessage() != nil:
		return msg.GetVideoMessage().GetCaption()
	case msg.GetDocumentMessage() != nil:
		return msg.GetDocumentMessage().GetCaption()
	}
	return ""
}

func extractMediaInfo(msg *waE2E.Message) mediaInfo {
	stamp := time.Now().Format("20060102_150405")
	if img := msg.GetImageMessage(); img != nil {
		return mediaInfo{"image", "image_" + stamp + ".jpg",
			img.GetURL(), img.GetMediaKey(), img.GetFileSHA256(), img.GetFileEncSHA256(), img.GetFileLength()}
	}
	if vid := msg.GetVideoMessage(); vid != nil {
		return mediaInfo{"video", "video_" + stamp + ".mp4",
			vid.GetURL(), vid.GetMediaKey(), vid.GetFileSHA256(), vid.GetFileEncSHA256(), vid.GetFileLength()}
	}
	if aud := msg.GetAudioMessage(); aud != nil {
		return mediaInfo{"audio", "audio_" + stamp + ".ogg",
			aud.GetURL(), aud.GetMediaKey(), aud.GetFileSHA256(), aud.GetFileEncSHA256(), aud.GetFileLength()}
	}
	if doc := msg.GetDocumentMessage(); doc != nil {
		filename := doc.GetFileName()
		if filename == "" {
			filename = "document_" + stamp
		}
		return mediaInfo{"document", filename,
			doc.GetURL(), doc.GetMediaKey(), doc.GetFileSHA256(), doc.GetFileEncSHA256(), doc.GetFileLength()}
	}
	return mediaInfo{}
}

// newStoredMessage turns a WhatsApp message into a messages row. ok is false when it has neither
// text nor media, which the bridge does not keep.
func newStoredMessage(id, chatJID, sender string, timestamp time.Time, isFromMe bool, msg *waE2E.Message) (m storedMessage, ok bool) {
	m = storedMessage{
		ID: id, ChatJID: chatJID, Sender: sender, Timestamp: timestamp, IsFromMe: isFromMe,
		Content: extractTextContent(msg), mediaInfo: extractMediaInfo(msg), ForwardingScore: forwardingScore(msg),
	}
	return m, m.Content != "" || m.Type != ""
}

func handleMessage(client *bridgeClient, messageStore *MessageStore, msg *events.Message) {
	// An edit or a delete changes an existing message: it is not a new one and does not move the chat's last message time.
	if pm := msg.Message.GetProtocolMessage(); pm != nil &&
		(pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT || pm.GetType() == waE2E.ProtocolMessage_REVOKE) {
		applyEditOrRevoke(client, messageStore, msg, pm)
		return
	}

	chatJID := msg.Info.Chat.String()
	name := chatName(client, messageStore, msg.Info.Chat, "")
	if err := messageStore.StoreChat(chatJID, name, msg.Info.Timestamp); err != nil {
		appLog.Warnf("Failed to store chat: %v", err)
	}

	if msg.Message.GetPollUpdateMessage() != nil {
		storePollVote(client, messageStore, msg)
		return
	}

	m, ok := newStoredMessage(msg.Info.ID, chatJID, msg.Info.Sender.User, msg.Info.Timestamp, msg.Info.IsFromMe, msg.Message)
	if !ok {
		return
	}
	if err := putMessage(messageStore.db, m); err != nil {
		appLog.Warnf("Failed to store message: %v", err)
		return
	}

	messageWebhook.send(webhookEvent{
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
	appLog.Infof("[%s] %s %s: %s%d chars", m.Timestamp.Format("2006-01-02 15:04:05"), direction, m.Sender, media, len(m.Content))
}
