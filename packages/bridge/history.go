package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types"
)

// historyWaiter is an on-demand history request waiting for the phone's answer.
type historyWaiter struct {
	chatJID string // the chat the answer is stored under
	done    chan struct{}
}

// historyWaiters maps the chat JID named in a request, which the phone's answer carries, to its waiter.
var historyWaiters sync.Map

// historyAnswerTimeout stays below the MCP server's request timeout (60 s in bridge.py).
var historyAnswerTimeout = 45 * time.Second

// requestChatHistory asks the phone for up to count messages older than the oldest stored message of
// the chat and waits for the answer, which handleHistorySync stores.
func requestChatHistory(ctx context.Context, client *bridgeClient, messageStore *MessageStore, chat types.JID, count int) (bool, string) {
	chatJID := chat.String()
	anchor := types.MessageInfo{MessageSource: types.MessageSource{Chat: chat}}
	if err := messageStore.db.QueryRow(
		"SELECT id, timestamp, is_from_me FROM messages WHERE chat_jid = ? ORDER BY timestamp LIMIT 1", chatJID,
	).Scan(&anchor.ID, &anchor.Timestamp, &anchor.IsFromMe); err != nil {
		return false, fmt.Sprintf("no stored message in %s to request older ones from: %v", chatJID, err)
	}

	// The phone does not answer requests that name a chat by its LID, so ask by the phone number.
	// The answer then comes under the phone number and is stored under the LID chat.
	if chat.Server == types.HiddenUserServer {
		if pn, err := client.Store.LIDs.GetPNForLID(ctx, chat); err == nil && !pn.IsEmpty() {
			anchor.Chat = pn.ToNonAD()
		}
	}

	waiter := &historyWaiter{chatJID: chatJID, done: make(chan struct{}, 1)}
	key := anchor.Chat.String()
	if _, busy := historyWaiters.LoadOrStore(key, waiter); busy {
		return false, fmt.Sprintf("a history request for %s is already waiting for the phone", chatJID)
	}
	defer historyWaiters.Delete(key)

	if _, err := client.SendPeerMessage(ctx, client.BuildHistorySyncRequest(&anchor, count)); err != nil {
		return false, fmt.Sprintf("error sending history request: %v", err)
	}

	select {
	case <-waiter.done:
	case <-time.After(historyAnswerTimeout):
		return true, fmt.Sprintf("history request sent, but the phone did not answer within %s (it must be online)", historyAnswerTimeout)
	case <-ctx.Done():
		return false, "history request canceled before the phone answered"
	}

	// Messages older than the anchor are the new ones: the anchor was the oldest stored message.
	var older int
	if err := messageStore.db.QueryRow(
		"SELECT COUNT(*) FROM messages WHERE chat_jid = ? AND timestamp < ?", chatJID, anchor.Timestamp,
	).Scan(&older); err != nil {
		return false, fmt.Sprintf("the phone answered, but counting the stored messages failed: %v", err)
	}
	return true, fmt.Sprintf("%d older message(s) stored", older)
}
