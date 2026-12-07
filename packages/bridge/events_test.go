package main

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

func historyMsg(id string, ts uint64) *waHistorySync.HistorySyncMsg {
	m := &waWeb.WebMessageInfo{
		Key:     &waCommon.MessageKey{ID: proto.String(id), FromMe: proto.Bool(false)},
		Message: &waE2E.Message{Conversation: proto.String("hi " + id)},
	}
	if ts != 0 {
		m.MessageTimestamp = proto.Uint64(ts)
	}
	return &waHistorySync.HistorySyncMsg{Message: m}
}

// A message without a timestamp at the start of the list must not drop the conversation.
func TestHistorySyncKeepsConversationWhenFirstMessageHasNoTimestamp(t *testing.T) {
	store := newTestStore(t)
	const chat = "5511999@s.whatsapp.net"
	// With the name already stored, GetChatName does not need the client.
	if err := store.StoreChat(chat, "Ana", time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
	newest := uint64(time.Date(2026, 1, 2, 0, 0, 0, 0, time.Local).Unix())
	sync := &events.HistorySync{Data: &waHistorySync.HistorySync{
		Conversations: []*waHistorySync.Conversation{{
			ID:       proto.String(chat),
			Messages: []*waHistorySync.HistorySyncMsg{historyMsg("no-timestamp", 0), historyMsg("b", newest), historyMsg("a", newest-60)},
		}},
	}}

	handleHistorySync(nil, store, sync, waLog.Noop)

	var n int
	if err := store.db.QueryRow("SELECT COUNT(*) FROM messages WHERE chat_jid = ?", chat).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("stored %d messages, want 2", n)
	}
	var last time.Time
	if err := store.db.QueryRow("SELECT last_message_time FROM chats WHERE jid = ?", chat).Scan(&last); err != nil {
		t.Fatal(err)
	}
	if last.Unix() != int64(newest) {
		t.Errorf("last_message_time = %v, want the newest message", last)
	}
}
