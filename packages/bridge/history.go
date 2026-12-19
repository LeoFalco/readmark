package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/LeoFalco/whatsapp-mcp/packages/bridgeapi"
	"github.com/LeoFalco/whatsapp-mcp/packages/whatsapp"

	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

type historyWaiter struct {
	chatJID string // the chat the answer is stored under
	done    chan struct{}
}

var historyAnswerTimeout = bridgeapi.HistoryAnswerTimeout

// requestChatHistory asks the phone for up to count messages older than the oldest stored message of
// the chat and waits for the answer, which handleHistorySync stores.
func requestChatHistory(ctx context.Context, client *bridgeClient, req bridgeapi.HistoryRequest) (string, error) {
	chat, err := whatsapp.ParseChatJID(req.ChatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	if req.Count <= 0 {
		req.Count = bridgeapi.DefaultHistoryCount
	}
	chatJID := chat.String()
	anchor := types.MessageInfo{MessageSource: types.MessageSource{Chat: chat}}
	if err := client.Messages.db.QueryRow(
		"SELECT id, timestamp, is_from_me FROM messages WHERE chat_jid = ? ORDER BY timestamp LIMIT 1", chatJID,
	).Scan(&anchor.ID, &anchor.Timestamp, &anchor.IsFromMe); err != nil {
		return "", fmt.Errorf("no stored message in %s to request older ones from: %w", chatJID, err)
	}

	// The phone does not answer requests that name a chat by its LID, so ask by the phone number.
	// The answer then comes under the phone number and is stored under the LID chat.
	if chat.Server == types.HiddenUserServer {
		if pn := counterpart(client, chat); !pn.IsEmpty() {
			anchor.Chat = pn.ToNonAD()
		}
	}

	waiter := &historyWaiter{chatJID: chatJID, done: make(chan struct{}, 1)}
	key := anchor.Chat.String()
	if _, busy := client.historyWaiters.LoadOrStore(key, waiter); busy {
		return "", fmt.Errorf("a history request for %s is already waiting for the phone", chatJID)
	}
	defer client.historyWaiters.Delete(key)

	if _, err := client.SendPeerMessage(ctx, client.BuildHistorySyncRequest(&anchor, req.Count)); err != nil {
		return "", fmt.Errorf("error sending history request: %w", err)
	}

	select {
	case <-waiter.done:
	case <-time.After(historyAnswerTimeout):
		return fmt.Sprintf("history request sent, but the phone did not answer within %s (it must be online)", historyAnswerTimeout), nil
	case <-ctx.Done():
		return "", errors.New("history request canceled before the phone answered")
	}

	var older int
	if err := client.Messages.db.QueryRow(
		"SELECT COUNT(*) FROM messages WHERE chat_jid = ? AND timestamp < ?", chatJID, anchor.Timestamp,
	).Scan(&older); err != nil {
		return "", fmt.Errorf("the phone answered, but counting the stored messages failed: %w", err)
	}
	return fmt.Sprintf("%d older message(s) stored", older), nil
}

// historySender is the stored sender of a history message: the participant in a group, the owner for
// the owner's messages, otherwise the other person in the chat.
func historySender(client *bridgeClient, chat types.JID, msg *waHistorySync.HistorySyncMsg) string {
	key := msg.GetMessage().GetKey()
	if key.GetFromMe() {
		return ownJID(client).User
	}
	// The sender column holds the user part, as for live messages, so edits and revokes find the message.
	if participant, err := types.ParseJID(key.GetParticipant()); err == nil && participant.User != "" {
		return participant.User
	}
	return chat.User
}

func handleHistorySync(client *bridgeClient, historySync *events.HistorySync) {
	appLog.Infof("Received history sync event with %d conversations", len(historySync.Data.Conversations))

	syncedCount := 0
	var answered []*historyWaiter
	for _, conversation := range historySync.Data.Conversations {
		if conversation.ID == nil {
			continue
		}

		chatJID := *conversation.ID
		if historySync.Data.GetSyncType() == waHistorySync.HistorySync_ON_DEMAND {
			if w, ok := client.historyWaiters.Load(chatJID); ok {
				waiter := w.(*historyWaiter)
				chatJID = waiter.chatJID
				answered = append(answered, waiter)
			}
		}

		jid, err := types.ParseJID(chatJID)
		if err != nil {
			appLog.Warnf("Failed to parse JID %s: %v", chatJID, err)
			continue
		}

		// The chat time is the time of the newest message that has one. The list order is not
		// guaranteed, and a message without a timestamp must not drop the whole conversation.
		var latest uint64
		for _, msg := range conversation.Messages {
			latest = max(latest, msg.GetMessage().GetMessageTimestamp())
		}
		if latest == 0 {
			continue
		}
		historyName := conversation.GetDisplayName()
		if historyName == "" {
			historyName = conversation.GetName()
		}
		if err := client.Messages.StoreChat(chatJID, chatName(client, jid, historyName), time.Unix(int64(latest), 0)); err != nil {
			appLog.Warnf("Failed to store history chat %s: %v", chatJID, err)
			continue
		}

		// One transaction per conversation: one commit instead of one fsync per message. In SQLite a
		// failed INSERT does not roll back the transaction, so the other messages are still stored.
		tx, err := client.Messages.db.Begin()
		if err != nil {
			appLog.Warnf("Failed to start history transaction for %s: %v", chatJID, err)
			continue
		}
		stored := 0
		for _, msg := range conversation.Messages {
			web := msg.GetMessage()
			ts := web.GetMessageTimestamp()
			if ts == 0 {
				continue
			}
			m, ok := newStoredMessage(web.GetKey().GetID(), chatJID, historySender(client, jid, msg),
				time.Unix(int64(ts), 0), web.GetKey().GetFromMe(), web.GetMessage())
			if !ok {
				continue
			}
			if err := putMessage(tx, m); err != nil {
				appLog.Warnf("Failed to store history message: %v", err)
			} else {
				stored++
			}
		}
		if err := tx.Commit(); err != nil {
			appLog.Warnf("Failed to commit history for %s: %v", chatJID, err)
			continue
		}
		syncedCount += stored
	}

	// Only after the commits, so the waiting request counts the stored messages.
	for _, waiter := range answered {
		select {
		case waiter.done <- struct{}{}:
		default:
		}
	}
	appLog.Infof("History sync complete. Stored %d messages.", syncedCount)
}
