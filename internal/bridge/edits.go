//go:build upstream

package bridge

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/LeoFalco/hub/internal/bridgeapi"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

// applyEditOrRevoke updates the stored message an incoming edit or delete for everyone points to.
// The row may be keyed by phone number or by LID, in the chat and in the sender, depending on how
// WhatsApp addressed the original message, so every known spelling is matched.
func applyEditOrRevoke(client *bridgeClient, msg *events.Message, pm *waE2E.ProtocolMessage) {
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
		applied, err = client.Messages.ApplyEdit(chats, targetID, msg.Info.IsFromMe, authors, extractTextContent(pm.GetEditedMessage()), at)
	} else {
		applied, err = client.Messages.ApplyRevoke(chats, targetID, msg.Info.IsFromMe, authors, at)
	}
	if err != nil {
		appLog.Warnf("Failed to apply %s of %s: %v", pm.GetType(), targetID, err)
		return
	}
	appLog.Infof("[%s] %s of %s by %s: applied=%t", at.Format(time.DateTime), pm.GetType(), targetID, msg.Info.Sender.User, applied)
}

// ownMessage loads a stored message for an edit or a delete for everyone. WhatsApp applies them only
// from the author, so a message the owner did not send is refused.
func ownMessage(messageStore *MessageStore, chatJID, messageID string) (storedMessage, types.JID, error) {
	m, chat, err := storedInChat(messageStore, chatJID, messageID)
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

func react(ctx context.Context, client *bridgeClient, req bridgeapi.ReactRequest) (string, error) {
	m, chat, err := storedInChat(client.Messages, req.ChatJID, req.MessageID)
	if err != nil {
		return "", err
	}
	msg := client.BuildReaction(chat, senderJID(client, m.Sender, m.IsFromMe), req.MessageID, req.Emoji)
	if _, err := client.SendMessage(ctx, chat, msg); err != nil {
		return "", fmt.Errorf("error sending reaction: %w", err)
	}
	return "reaction sent", nil
}

func editMessage(ctx context.Context, client *bridgeClient, req bridgeapi.EditRequest) (string, error) {
	m, chat, err := ownMessage(client.Messages, req.ChatJID, req.MessageID)
	switch {
	case err != nil:
		return "", err
	case m.Type != "":
		return "", errors.New("only text messages can be edited")
	case time.Since(m.Timestamp) > bridgeapi.EditWindow:
		return "", fmt.Errorf("message is older than %.0f minutes and can no longer be edited", bridgeapi.EditWindow.Minutes())
	}
	edit := client.BuildEdit(chat, req.MessageID, &waE2E.Message{Conversation: proto.String(req.Message)})
	if _, err := client.SendMessage(ctx, chat, edit); err != nil {
		return "", fmt.Errorf("error sending edit: %w", err)
	}
	if _, err := client.Messages.ApplyEdit([]string{req.ChatJID}, req.MessageID, true, nil, req.Message, time.Now()); err != nil {
		return "", fmt.Errorf("edited on WhatsApp but failed to save the new text: %w", err)
	}
	return "message edited", nil
}

func deleteMessage(ctx context.Context, client *bridgeClient, ref bridgeapi.MessageRef) (string, error) {
	m, chat, err := ownMessage(client.Messages, ref.ChatJID, ref.MessageID)
	switch {
	case err != nil:
		return "", err
	case time.Since(m.Timestamp) > bridgeapi.DeleteWindow:
		// The other phones ignore a later revoke, so sending it would only erase the local copy.
		return "", fmt.Errorf("message is older than %.0f hours and can no longer be deleted for everyone", bridgeapi.DeleteWindow.Hours())
	}
	if _, err := client.SendMessage(ctx, chat, client.BuildRevoke(chat, types.EmptyJID, ref.MessageID)); err != nil {
		return "", fmt.Errorf("error sending delete: %w", err)
	}
	if _, err := client.Messages.ApplyRevoke([]string{ref.ChatJID}, ref.MessageID, true, nil, time.Now()); err != nil {
		return "", fmt.Errorf("deleted on WhatsApp but failed to save the deletion: %w", err)
	}
	return "message deleted", nil
}
