package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/google/uuid"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// newTenant inserts a tenant as the superuser (the tenants table has no row level security).
func newTenant(t *testing.T, d *dbtest.DB) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := d.Admin.QueryRow(context.Background(), "INSERT INTO tenants DEFAULT VALUES RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func mustStore(t *testing.T, s *store.Store, tenant uuid.UUID, msgs ...store.Message) {
	t.Helper()
	for _, m := range msgs {
		if err := s.StoreMessage(context.Background(), tenant, m); err != nil {
			t.Fatalf("StoreMessage %s: %v", m.ID, err)
		}
	}
}

func ids(msgs []store.Message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.ID
	}
	return out
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestListAndFilterMessages(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	tenant := newTenant(t, d)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const alice, bob = "111@s.whatsapp.net", "222@s.whatsapp.net"

	if err := s.StoreChat(ctx, tenant, store.Chat{JID: alice, Name: "Alice", LastMessageTime: base.Add(2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := s.StoreChat(ctx, tenant, store.Chat{JID: bob, Name: "Bob", LastMessageTime: base.Add(3 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	mustStore(t, s, tenant,
		store.Message{ID: "a1", ChatJID: alice, Sender: "111", Content: "hello there", Timestamp: base},
		store.Message{ID: "a2", ChatJID: alice, Content: "lunch at noon?", Timestamp: base.Add(time.Hour), IsFromMe: true},
		store.Message{ID: "a3", ChatJID: alice, Sender: "111", Content: "100% sure", Timestamp: base.Add(2 * time.Hour),
			MediaType: "image", MediaKey: []byte{1, 2}, FileLength: 42},
		store.Message{ID: "b1", ChatJID: bob, Sender: "222", Content: "Hello from Bob", Timestamp: base.Add(3 * time.Hour)},
	)

	tests := []struct {
		name string
		f    store.MessageFilter
		want []string
	}{
		{"all newest first", store.MessageFilter{}, []string{"b1", "a3", "a2", "a1"}},
		{"chat", store.MessageFilter{ChatJID: alice}, []string{"a3", "a2", "a1"}},
		{"after", store.MessageFilter{After: base}, []string{"b1", "a3", "a2"}},
		{"before", store.MessageFilter{Before: base.Add(2 * time.Hour)}, []string{"a2", "a1"}},
		{"query is case-insensitive", store.MessageFilter{Query: "HELLO"}, []string{"b1", "a1"}},
		{"query wildcard is literal", store.MessageFilter{Query: "0%"}, []string{"a3"}},
		{"limit and offset", store.MessageFilter{Limit: 2, Offset: 1}, []string{"a3", "a2"}},
		{"combined", store.MessageFilter{ChatJID: alice, After: base, Query: "noon"}, []string{"a2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.ListMessages(ctx, tenant, tt.f)
			if err != nil {
				t.Fatal(err)
			}
			if !equal(ids(got), tt.want) {
				t.Fatalf("got %v, want %v", ids(got), tt.want)
			}
		})
	}

	chats, err := s.ListChatSummaries(ctx, tenant, store.ChatFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 2 || chats[0].JID != bob || chats[1].Name != "Alice" {
		t.Fatalf("chats = %+v", chats)
	}
	chats, err = s.ListChatSummaries(ctx, tenant, store.ChatFilter{Query: "ali"})
	if err != nil {
		t.Fatal(err)
	}
	if len(chats) != 1 || chats[0].JID != alice {
		t.Fatalf("chats matching ali = %+v", chats)
	}

	m, err := s.GetMessage(ctx, tenant, alice, "a3")
	if err != nil {
		t.Fatal(err)
	}
	if m.MediaType != "image" || m.FileLength != 42 || len(m.MediaKey) != 2 || !m.Timestamp.Equal(base.Add(2*time.Hour)) {
		t.Fatalf("GetMessage = %+v", m)
	}
	if _, err := s.GetMessage(ctx, tenant, alice, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing message: err = %v, want ErrNotFound", err)
	}
}

func TestStoreMessageKeepsEdits(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	tenant := newTenant(t, d)
	const chat = "333@s.whatsapp.net"
	at := time.Now().UTC().Truncate(time.Microsecond)

	mustStore(t, s, tenant, store.Message{ID: "m", ChatJID: chat, Content: "original", Timestamp: at})
	if _, err := d.Admin.Exec(ctx, "UPDATE messages SET content = 'edited', edited_at = now() WHERE id = 'm'"); err != nil {
		t.Fatal(err)
	}
	// History sync delivers the original again.
	mustStore(t, s, tenant, store.Message{ID: "m", ChatJID: chat, Content: "original", Timestamp: at})
	m, err := s.GetMessage(ctx, tenant, chat, "m")
	if err != nil {
		t.Fatal(err)
	}
	if m.Content != "edited" || m.EditedAt == nil {
		t.Fatalf("redelivery overwrote the edit: %+v", m)
	}
}

func TestUpsertContact(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	tenant := newTenant(t, d)

	if err := s.UpsertContact(ctx, tenant, store.Contact{JID: "444@s.whatsapp.net", FullName: "Dana", PushName: "D"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertContact(ctx, tenant, store.Contact{JID: "444@s.whatsapp.net", PushName: "Dee"}); err != nil {
		t.Fatal(err)
	}
	var full, push string
	if err := d.Admin.QueryRow(ctx, "SELECT full_name, push_name FROM contacts WHERE tenant_id = $1", tenant).Scan(&full, &push); err != nil {
		t.Fatal(err)
	}
	if full != "Dana" || push != "Dee" {
		t.Fatalf("contact = %q, %q", full, push)
	}
}

func TestDeleteOlderThanAcrossTenants(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	a, b := newTenant(t, d), newTenant(t, d)
	now := time.Now().UTC()
	cutoff := now.Add(-7 * 24 * time.Hour)
	const chat = "555@s.whatsapp.net"

	mustStore(t, s, a,
		store.Message{ID: "a-old", ChatJID: chat, Content: "x", Timestamp: cutoff.Add(-time.Hour)},
		store.Message{ID: "a-new", ChatJID: chat, Content: "x", Timestamp: cutoff.Add(time.Hour)},
	)
	mustStore(t, s, b,
		store.Message{ID: "b-old", ChatJID: chat, Content: "x", Timestamp: cutoff.Add(-48 * time.Hour)},
		store.Message{ID: "b-new", ChatJID: chat, Content: "x", Timestamp: now},
	)

	n, err := s.DeleteOlderThan(ctx, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("deleted %d, want 2", n)
	}
	rows, err := d.Admin.Query(ctx, "SELECT id FROM messages ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !equal(left, []string{"a-new", "b-new"}) {
		t.Fatalf("left %v", left)
	}
}

func TestDeleteOlderThanAlsoDropsOldPollsAndEmptyChats(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	a := newTenant(t, d)
	now := time.Now().UTC()
	cutoff := now.Add(-7 * 24 * time.Hour)
	const oldChat, liveChat, quietChat = "1@s.whatsapp.net", "2@s.whatsapp.net", "3@s.whatsapp.net"

	mustStore(t, s, a,
		store.Message{ID: "old", ChatJID: oldChat, Content: "x", Timestamp: cutoff.Add(-time.Hour)},
		store.Message{ID: "live", ChatJID: liveChat, Content: "x", Timestamp: now},
	)
	// A chat with a recent activity time but no stored message (e.g. a group name) stays.
	if err := s.StoreChat(ctx, a, store.Chat{JID: quietChat, Name: "Quiet", LastMessageTime: now}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []store.Poll{
		{ID: "p-old", ChatJID: liveChat, Question: "q", Options: []string{"a", "b"}, CreatedAt: cutoff.Add(-time.Hour)},
		{ID: "p-new", ChatJID: liveChat, Question: "q", Options: []string{"a", "b"}, CreatedAt: now},
	} {
		if err := s.StorePoll(ctx, a, p); err != nil {
			t.Fatal(err)
		}
		if _, err := s.StorePollVote(ctx, a, store.PollVote{PollID: p.ID, Voter: "9", Options: []string{"a"}, VotedAt: p.CreatedAt}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := s.DeleteOlderThan(ctx, cutoff); err != nil {
		t.Fatal(err)
	}
	list := func(q string) []string {
		rows, err := d.Admin.Query(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for rows.Next() {
			var v string
			rows.Scan(&v)
			out = append(out, v)
		}
		return out
	}
	if got := list("SELECT jid FROM chats ORDER BY jid"); !equal(got, []string{liveChat, quietChat}) {
		t.Errorf("chats left %v", got)
	}
	if got := list("SELECT id FROM polls"); !equal(got, []string{"p-new"}) {
		t.Errorf("polls left %v", got)
	}
	if got := list("SELECT poll_id FROM poll_votes"); !equal(got, []string{"p-new"}) {
		t.Errorf("votes left %v", got)
	}
}
