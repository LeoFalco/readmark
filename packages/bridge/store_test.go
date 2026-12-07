package main

import (
	"os"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *MessageStore {
	t.Helper()
	t.Chdir(t.TempDir())
	store, err := NewMessageStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestMarkChatReadKeepsLatestAcrossStoreChat(t *testing.T) {
	store := newTestStore(t)
	const chat = "5511999@s.whatsapp.net"
	t1 := time.Date(2026, 1, 1, 10, 0, 0, 0, time.Local)
	t2 := t1.Add(time.Hour)

	if err := store.StoreChat(chat, "Ana", t1); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkChatRead(chat, t2); err != nil {
		t.Fatal(err)
	}
	// An older read (from a device that is behind) does not move the pointer back.
	if err := store.MarkChatRead(chat, t1); err != nil {
		t.Fatal(err)
	}
	// A new message rewrites the chat, and the upsert must not clear last_read.
	if err := store.StoreChat(chat, "Ana", t2.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	var lastRead time.Time
	if err := store.db.QueryRow("SELECT last_read FROM chats WHERE jid = ?", chat).Scan(&lastRead); err != nil {
		t.Fatal(err)
	}
	if !lastRead.Equal(t2) {
		t.Errorf("last_read = %v, want %v", lastRead, t2)
	}
}

func TestUnreadSinceCountsOnlyAfterReadAndOwnReply(t *testing.T) {
	store := newTestStore(t)
	const chat = "5511999@s.whatsapp.net"
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.Local)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	if err := store.StoreChat(chat, "Ana", at(5)); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkChatRead(chat, at(1)); err != nil {
		t.Fatal(err)
	}
	msgs := []struct {
		id   string
		min  int
		mine bool
	}{
		{"read", 0, false},     // before the read
		{"answered", 2, false}, // before my reply
		{"mine", 3, true},
		{"new", 4, false},
	}
	for _, m := range msgs {
		if err := store.StoreMessage(m.id, chat, "5511999", "hi", at(m.min), m.mine, "", "", "", nil, nil, nil, 0); err != nil {
			t.Fatal(err)
		}
	}

	rows, err := store.db.Query("SELECT m.id FROM messages m WHERE m.chat_jid = ? AND m.is_from_me = 0 AND m.timestamp > "+unreadSince, chat)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "new" {
		t.Errorf("unread = %v, want [new]", got)
	}
}

func TestStoreMessageSkipsEmpty(t *testing.T) {
	store := newTestStore(t)
	if err := store.StoreMessage("e", "5511999@s.whatsapp.net", "5511999", "", time.Now(), false, "", "", "", nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	var n int
	store.db.QueryRow("SELECT COUNT(*) FROM messages").Scan(&n)
	if n != 0 {
		t.Errorf("stored %d messages, want 0", n)
	}
}

func TestApplyRevokeWithoutAuthorMatchesNothing(t *testing.T) {
	store := newTestStore(t)
	store.StoreChat("5511999@s.whatsapp.net", "Ana", time.Now())
	store.StoreMessage("m", "5511999@s.whatsapp.net", "", "hi", time.Now(), false, "", "", "", nil, nil, nil, 0)
	if applied, err := store.ApplyRevoke([]string{"5511999@s.whatsapp.net"}, "m", false, nil, time.Now()); applied || err != nil {
		t.Errorf("revoke without author = %t %v", applied, err)
	}
}

func TestNewMessageStoreReopensMigratedStore(t *testing.T) {
	store := newTestStore(t)
	store.Close()
	again, err := NewMessageStore()
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
}

func TestNewMessageStoreFailsWithoutStoreDir(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("store", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewMessageStore(); err == nil {
		t.Error("expected an error when store/ is a file")
	}
}
