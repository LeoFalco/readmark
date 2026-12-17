//go:build upstream

package bridge

import (
	"time"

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

// remoteMedia is what the media messages have in common: where the file is and how to decrypt it.
type remoteMedia interface {
	GetURL() string
	GetMediaKey() []byte
	GetFileSHA256() []byte
	GetFileEncSHA256() []byte
	GetFileLength() uint64
}

// extractMediaInfo names the file after the message time, so a message delivered again keeps the name
// of the file already downloaded.
func extractMediaInfo(msg *waE2E.Message, sent time.Time) mediaInfo {
	stamp := sent.Local().Format("20060102_150405")
	var kind, filename string
	var media remoteMedia
	switch {
	case msg.GetImageMessage() != nil:
		kind, filename, media = "image", "image_"+stamp+".jpg", msg.GetImageMessage()
	case msg.GetVideoMessage() != nil:
		kind, filename, media = "video", "video_"+stamp+".mp4", msg.GetVideoMessage()
	case msg.GetAudioMessage() != nil:
		kind, filename, media = "audio", "audio_"+stamp+".ogg", msg.GetAudioMessage()
	case msg.GetDocumentMessage() != nil:
		kind, filename, media = "document", msg.GetDocumentMessage().GetFileName(), msg.GetDocumentMessage()
		if filename == "" {
			filename = "document_" + stamp
		}
	default:
		return mediaInfo{}
	}
	return mediaInfo{kind, filename, media.GetURL(), media.GetMediaKey(), media.GetFileSHA256(), media.GetFileEncSHA256(), media.GetFileLength()}
}

// newStoredMessage turns a WhatsApp message into a messages row. ok is false when it has neither
// text nor media, which the bridge does not keep.
func newStoredMessage(id, chatJID, sender string, timestamp time.Time, isFromMe bool, msg *waE2E.Message) (m storedMessage, ok bool) {
	m = storedMessage{
		ID: id, ChatJID: chatJID, Sender: sender, Timestamp: timestamp, IsFromMe: isFromMe,
		Content: extractTextContent(msg), mediaInfo: extractMediaInfo(msg, timestamp), ForwardingScore: forwardingScore(msg),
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
