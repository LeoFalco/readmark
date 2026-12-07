package main

import (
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
	// Leitura mais antiga (outro aparelho atrasado) não volta o ponteiro.
	if err := store.MarkChatRead(chat, t1); err != nil {
		t.Fatal(err)
	}
	// Mensagem nova regrava o chat; o upsert não pode zerar o last_read.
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
		{"lida", 0, false},       // antes da leitura
		{"respondida", 2, false}, // antes da minha resposta
		{"minha", 3, true},
		{"nova", 4, false},
	}
	for _, m := range msgs {
		if err := store.StoreMessage(m.id, chat, "5511999", "oi", at(m.min), m.mine, "", "", "", nil, nil, nil, 0); err != nil {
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
	if len(got) != 1 || got[0] != "nova" {
		t.Errorf("unread = %v, want [nova]", got)
	}
}
