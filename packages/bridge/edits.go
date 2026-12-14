package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// How long after sending WhatsApp still applies an edit and a delete for everyone. The MCP tool
// descriptions (packages/mcp/descriptions.go) state these limits too.
const (
	editWindow   = 15 * time.Minute
	deleteWindow = 60 * time.Hour
)

// applyEditOrRevoke updates the stored message an incoming edit or delete for everyone points to.
// The row may be keyed by phone number or by LID, in the chat and in the sender, depending on how
// WhatsApp addressed the original message, so every known spelling is matched.
func applyEditOrRevoke(client *bridgeClient, messageStore *MessageStore, msg *events.Message, pm *waE2E.ProtocolMessage) {
	chats := []string{msg.Info.Chat.String()}
	if other := counterpart(client, msg.Info.Chat); !other.IsEmpty() {
		chats = append(chats, other.String())
	}
	var authors []string
	for _, jid := range []types.JID{msg.Info.Sender, msg.Info.SenderAlt, counterpart(client, msg.Info.Sender)} {
		if jid.User != "" {
			authors = append(authors, jid.User)
		}
	}
	at := msg.Info.Timestamp
	if ms := pm.GetTimestampMS(); ms != 0 {
		at = time.UnixMilli(ms)
	}
	targetID := pm.GetKey().GetID()
	var applied bool
	var err error
	if pm.GetType() == waE2E.ProtocolMessage_MESSAGE_EDIT {
		applied, err = messageStore.ApplyEdit(chats, targetID, msg.Info.IsFromMe, authors, extractTextContent(pm.GetEditedMessage()), at)
	} else {
		applied, err = messageStore.ApplyRevoke(chats, targetID, msg.Info.IsFromMe, authors, at)
	}
	if err != nil {
		appLog.Warnf("Failed to apply %s of %s: %v", pm.GetType(), targetID, err)
		return
	}
	appLog.Infof("[%s] %s of %s by %s: applied=%t", at.Format("2006-01-02 15:04:05"), pm.GetType(), targetID, msg.Info.Sender.User, applied)
}

type messageRef struct {
	ChatJID   string `json:"chat_jid"`
	MessageID string `json:"message_id"`
}

func storedInChat(messageStore *MessageStore, ref messageRef) (storedMessage, types.JID, error) {
	m, err := messageStore.Message(ref.ChatJID, ref.MessageID)
	if err != nil {
		return m, types.JID{}, fmt.Errorf("message not found: %s", ref.MessageID)
	}
	chat, err := parseChatJID(ref.ChatJID)
	if err != nil {
		return m, chat, fmt.Errorf("invalid chat_jid: %w", err)
	}
	return m, chat, nil
}

// ownMessage loads a stored message for an edit or a delete for everyone. WhatsApp applies them only
// from the author, so a message the owner did not send is refused.
func ownMessage(messageStore *MessageStore, ref messageRef) (storedMessage, types.JID, error) {
	m, chat, err := storedInChat(messageStore, ref)
	switch {
	case err != nil:
		return m, chat, err
	case !m.IsFromMe:
		return m, chat, errors.New("only your own messages can be edited or deleted")
	case m.Deleted:
		return m, chat, errors.New("message was already deleted")
	}
	return m, chat, nil
}

type reactRequest struct {
	messageRef
	Emoji string `json:"emoji"`
}

// react reacts to a stored message. An empty emoji removes the reaction.
func react(ctx context.Context, client *bridgeClient, messageStore *MessageStore, req reactRequest) (string, error) {
	m, chat, err := storedInChat(messageStore, req.messageRef)
	if err != nil {
		return "", err
	}
	msg := client.BuildReaction(chat, senderJID(client, m.Sender, m.IsFromMe), req.MessageID, req.Emoji)
	if _, err := client.SendMessage(ctx, chat, msg); err != nil {
		return "", fmt.Errorf("error sending reaction: %w", err)
	}
	return "reaction sent", nil
}

type editRequest struct {
	messageRef
	Message string `json:"message"`
}

// editMessage replaces the text of a text message the owner sent.
func editMessage(ctx context.Context, client *bridgeClient, messageStore *MessageStore, req editRequest) (string, error) {
	m, chat, err := ownMessage(messageStore, req.messageRef)
	switch {
	case err != nil:
		return "", err
	case m.Type != "":
		return "", errors.New("only text messages can be edited")
	case time.Since(m.Timestamp) > editWindow:
		return "", fmt.Errorf("message is older than %.0f minutes and can no longer be edited", editWindow.Minutes())
	}
	edit := client.BuildEdit(chat, req.MessageID, &waE2E.Message{Conversation: proto.String(req.Message)})
	if _, err := client.SendMessage(ctx, chat, edit); err != nil {
		return "", fmt.Errorf("error sending edit: %w", err)
	}
	if _, err := messageStore.ApplyEdit([]string{req.ChatJID}, req.MessageID, true, nil, req.Message, time.Now()); err != nil {
		return "", fmt.Errorf("edited on WhatsApp but failed to save the new text: %w", err)
	}
	return "message edited", nil
}

// deleteMessage deletes a message the owner sent, for everyone in the chat.
func deleteMessage(ctx context.Context, client *bridgeClient, messageStore *MessageStore, ref messageRef) (string, error) {
	m, chat, err := ownMessage(messageStore, ref)
	switch {
	case err != nil:
		return "", err
	case time.Since(m.Timestamp) > deleteWindow:
		// The other phones ignore a later revoke, so sending it would only erase the local copy.
		return "", fmt.Errorf("message is older than %.0f hours and can no longer be deleted for everyone", deleteWindow.Hours())
	}
	if _, err := client.SendMessage(ctx, chat, client.BuildRevoke(chat, types.EmptyJID, ref.MessageID)); err != nil {
		return "", fmt.Errorf("error sending delete: %w", err)
	}
	if _, err := messageStore.ApplyRevoke([]string{ref.ChatJID}, ref.MessageID, true, nil, time.Now()); err != nil {
		return "", fmt.Errorf("deleted on WhatsApp but failed to save the deletion: %w", err)
	}
	return "message deleted", nil
}
