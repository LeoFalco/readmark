package main

import (
	"context"
	"fmt"
	"time"

	"github.com/LeoFalco/whatsapp-mcp/packages/bridgeapi"
	"github.com/LeoFalco/whatsapp-mcp/packages/whatsapp"

	"go.mau.fi/whatsmeow/types"
)

// markRead marks the chat's unread incoming messages as read (the other people see the blue ticks).
func markRead(ctx context.Context, client *bridgeClient, req bridgeapi.ChatRequest) (string, error) {
	chat, err := whatsapp.ParseChatJID(req.ChatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	rows, err := client.Messages.db.Query("SELECT id, sender, timestamp FROM unread_messages WHERE chat_jid = ?", req.ChatJID)
	if err != nil {
		return "", fmt.Errorf("database error: %w", err)
	}
	defer rows.Close()
	bySender := map[string][]types.MessageID{}
	// The chat is read up to the newest message marked here, not up to now, so a message that
	// arrives while the receipts are sent stays unread.
	var newest time.Time
	for rows.Next() {
		var id, sender string
		var ts time.Time
		if err := rows.Scan(&id, &sender, &ts); err != nil {
			return "", fmt.Errorf("database error: %w", err)
		}
		bySender[sender] = append(bySender[sender], id)
		if ts.After(newest) {
			newest = ts
		}
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("database error: %w", err)
	}
	rows.Close()

	total := 0
	for sender, ids := range bySender {
		// In a group the receipt needs the sender.
		receiptSender := types.EmptyJID
		if chat.Server == types.GroupServer {
			receiptSender = senderJID(client, sender, false)
		}
		if err := client.MarkRead(ctx, ids, time.Now(), chat, receiptSender); err != nil {
			return "", fmt.Errorf("error marking as read: %w", err)
		}
		total += len(ids)
	}
	if total > 0 {
		if err := client.Messages.MarkChatRead(req.ChatJID, newest); err != nil {
			return "", fmt.Errorf("marked %d message(s) on WhatsApp but failed to save read state: %w", total, err)
		}
	}
	return fmt.Sprintf("%d message(s) marked as read", total), nil
}
