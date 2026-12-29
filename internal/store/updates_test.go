package store_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/store"
)

func TestEditRevokeAndRead(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	tenant := newTenant(t, d)
	base := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	const chat, lid = "5511999990001@s.whatsapp.net", "123@lid"
	mustStore(t, s, tenant,
		store.Message{ID: "in1", ChatJID: chat, Sender: "5511999990001", Content: "hello", Timestamp: base},
		store.Message{ID: "mine", ChatJID: chat, Sender: "me", Content: "hi", Timestamp: base.Add(time.Minute), IsFromMe: true},
		store.Message{ID: "in2", ChatJID: chat, Sender: "5511999990001", Content: "photo", Timestamp: base.Add(2 * time.Minute),
			MediaType: "image", URL: "https://mmg.whatsapp.net/x", MediaKey: []byte{1}, FileLength: 10},
		store.Message{ID: "in3", ChatJID: chat, Sender: "5511999990001", Content: "more", Timestamp: base.Add(3 * time.Minute)},
	)

	// Someone else cannot edit the contact's message; the author can, under either address.
	if ok, err := s.ApplyEdit(ctx, tenant, []string{chat}, "in1", store.Author{Users: []string{"999"}}, "x", base); err != nil || ok {
		t.Fatalf("edit by another user: %t, %v", ok, err)
	}
	if ok, err := s.ApplyEdit(ctx, tenant, []string{lid, chat}, "in1", store.Author{Users: []string{"123", "5511999990001"}}, "hello!", base); err != nil || !ok {
		t.Fatalf("edit by the author: %t, %v", ok, err)
	}
	if ok, err := s.ApplyEdit(ctx, tenant, []string{chat}, "mine", store.Author{Users: []string{"me"}}, "x", base); err != nil || ok {
		t.Fatalf("a contact editing the owner's message: %t, %v", ok, err)
	}
	if ok, err := s.ApplyRevoke(ctx, tenant, []string{chat}, "in2", store.Author{Users: []string{"5511999990001"}}, base); err != nil || !ok {
		t.Fatalf("revoke: %t, %v", ok, err)
	}
	m, err := s.GetMessage(ctx, tenant, chat, "in2")
	if err != nil {
		t.Fatal(err)
	}
	if m.DeletedAt == nil || m.Content != "" || m.URL != "" || m.MediaKey != nil || m.MediaType != "image" {
		t.Fatalf("revoked message %+v", m)
	}
	// A history sync delivering the edited message again keeps the edit.
	mustStore(t, s, tenant, store.Message{ID: "in1", ChatJID: chat, Sender: "5511999990001", Content: "hello", Timestamp: base})
	if m, _ := s.GetMessage(ctx, tenant, chat, "in1"); m.Content != "hello!" || m.EditedAt == nil {
		t.Fatalf("edited message after redelivery %+v", m)
	}

	// Unread: incoming messages after the owner's last message (in2, in3).
	unread, err := s.UnreadChats(ctx, tenant, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(unread) != 1 || unread[0].JID != chat || unread[0].UnreadCount != 2 || !unread[0].LastMessage.Equal(base.Add(3*time.Minute)) {
		t.Fatalf("unread %+v", unread)
	}
	msgs, err := s.UnreadMessages(ctx, tenant, chat)
	if err != nil || !equal(ids(msgs), []string{"in2", "in3"}) {
		t.Fatalf("unread messages %v, %v", ids(msgs), err)
	}
	// A read receipt up to in2 leaves in3; an older one does not move last_read back.
	if err := s.MarkChatRead(ctx, tenant, chat, base.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkChatRead(ctx, tenant, chat, base); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := s.UnreadMessages(ctx, tenant, chat); !equal(ids(msgs), []string{"in3"}) {
		t.Fatalf("unread after receipt %v", ids(msgs))
	}

	if err := s.SetMediaURL(ctx, tenant, chat, "in3", "https://mmg.whatsapp.net/new"); err != nil {
		t.Fatal(err)
	}
	if m, err := s.FindMessage(ctx, tenant, "in3", ""); err != nil || m.URL != "https://mmg.whatsapp.net/new" {
		t.Fatalf("FindMessage %+v, %v", m, err)
	}
	if _, err := s.FindMessage(ctx, tenant, "in3", "other@s.whatsapp.net"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("FindMessage in another chat: %v", err)
	}
	if m, err := s.OldestMessage(ctx, tenant, chat); err != nil || m.ID != "in1" {
		t.Fatalf("OldestMessage %s, %v", m.ID, err)
	}
	if n, err := s.CountBefore(ctx, tenant, chat, base.Add(2*time.Minute)); err != nil || n != 2 {
		t.Fatalf("CountBefore %d, %v", n, err)
	}
}

func TestChatSummariesAndNames(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	tenant := newTenant(t, d)
	base := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	const alice, group, lid = "5511999990001@s.whatsapp.net", "120363000000000001@g.us", "123@lid"
	for _, c := range []store.Chat{{JID: alice, Name: "Alice", LastMessageTime: base}, {JID: group, Name: "Family", LastMessageTime: base.Add(time.Hour)}, {JID: lid}} {
		if err := s.StoreChat(ctx, tenant, c); err != nil {
			t.Fatal(err)
		}
	}
	mustStore(t, s, tenant,
		store.Message{ID: "a1", ChatJID: alice, Sender: "5511999990001", Content: "old", Timestamp: base.Add(-time.Hour)},
		store.Message{ID: "a2", ChatJID: alice, Sender: "5511999990001", Content: "new", Timestamp: base},
		store.Message{ID: "g1", ChatJID: group, Sender: "5511999990001", Content: "in group", Timestamp: base.Add(time.Hour)},
	)
	if err := s.UpsertContact(ctx, tenant, store.Contact{JID: "5511999990003@s.whatsapp.net", FullName: "Carol Smith", PushName: "carol"}); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListChatSummaries(ctx, tenant, store.ChatFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var jids []string
	for _, c := range got {
		jids = append(jids, c.JID)
	}
	if !equal(jids, []string{group, alice, lid}) || got[1].Last == nil || got[1].Last.ID != "a2" || got[2].Last != nil {
		t.Fatalf("summaries %v (alice last %+v)", jids, got[1].Last)
	}
	byName, _ := s.ListChatSummaries(ctx, tenant, store.ChatFilter{ByName: true})
	if byName[0].JID != lid || byName[1].JID != alice {
		t.Fatalf("by name: %s, %s", byName[0].JID, byName[1].JID)
	}
	direct, _ := s.ListChatSummaries(ctx, tenant, store.ChatFilter{JIDContains: "5511999990001", ExcludeGroups: true})
	if len(direct) != 1 || direct[0].JID != alice {
		t.Fatalf("direct %+v", direct)
	}
	involving, _ := s.ListChatSummaries(ctx, tenant, store.ChatFilter{Participant: "5511999990001"})
	if len(involving) != 2 {
		t.Fatalf("participant chats %+v", involving)
	}
	if c, err := s.GetChat(ctx, tenant, alice); err != nil || c.Name != "Alice" || c.Last.ID != "a2" {
		t.Fatalf("GetChat %+v, %v", c, err)
	}
	if _, err := s.GetChat(ctx, tenant, "none@s.whatsapp.net"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetChat missing: %v", err)
	}
	msgs, _ := s.ListMessages(ctx, tenant, store.MessageFilter{Involving: "5511999990001", Ascending: true})
	if !equal(ids(msgs), []string{"a1", "a2", "g1"}) {
		t.Fatalf("involving %v", ids(msgs))
	}

	names, err := s.LookupNames(ctx, tenant, []string{alice, "5511999990003@s.whatsapp.net", "x@s.whatsapp.net"})
	if err != nil {
		t.Fatal(err)
	}
	if names[alice].Chat != "Alice" || names["5511999990003@s.whatsapp.net"].Contact != "Carol Smith" || len(names) != 2 {
		t.Fatalf("names %+v", names)
	}
	contacts, err := s.SearchContacts(ctx, tenant, "CAROL", 10)
	if err != nil || len(contacts) != 1 || contacts[0].FullName != "Carol Smith" {
		t.Fatalf("contacts %+v, %v", contacts, err)
	}
}

func TestNewIncomingFollowsTheSequence(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	tenant, other := newTenant(t, d), newTenant(t, d)
	now := time.Now()
	start, err := s.MaxSeq(ctx, tenant)
	if err != nil {
		t.Fatal(err)
	}
	mustStore(t, s, tenant,
		store.Message{ID: "1", ChatJID: "a@s.whatsapp.net", Content: "x", Timestamp: now},
		store.Message{ID: "2", ChatJID: "b@s.whatsapp.net", Content: "x", Timestamp: now},
		store.Message{ID: "3", ChatJID: "a@s.whatsapp.net", Content: "x", Timestamp: now, IsFromMe: true},
		store.Message{ID: "old", ChatJID: "a@s.whatsapp.net", Content: "x", Timestamp: now.Add(-time.Hour)},
	)
	mustStore(t, s, other, store.Message{ID: "o", ChatJID: "a@s.whatsapp.net", Content: "x", Timestamp: now})

	all, err := s.NewIncoming(ctx, tenant, start, now.Add(-time.Minute), nil)
	if err != nil || !equal(ids(all), []string{"1", "2"}) {
		t.Fatalf("all %v, %v", ids(all), err)
	}
	onlyA, _ := s.NewIncoming(ctx, tenant, start, now.Add(-time.Minute), []string{"a@s.whatsapp.net"})
	if !equal(ids(onlyA), []string{"1"}) {
		t.Fatalf("chat a %v", ids(onlyA))
	}
	after, _ := s.NewIncoming(ctx, tenant, all[0].Seq, now.Add(-time.Minute), nil)
	if !equal(ids(after), []string{"2"}) {
		t.Fatalf("after first %v", ids(after))
	}
}

func TestPollsAndVotes(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	tenant := newTenant(t, d)
	at := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	const group = "120363000000000001@g.us"

	if err := s.StorePoll(ctx, tenant, store.Poll{ID: "p1", ChatJID: group, Question: "Q?", Options: []string{"a", "b"}, CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if err := s.StorePoll(ctx, tenant, store.Poll{ID: "p2", ChatJID: group, Question: "Later?", Options: []string{"x", "y"}, CreatedAt: at.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if p, err := s.GetPoll(ctx, tenant, "", group); err != nil || p.ID != "p2" {
		t.Fatalf("latest poll %+v, %v", p, err)
	}
	p, err := s.GetPoll(ctx, tenant, "p1", "")
	if err != nil || !slices.Equal(p.Options, []string{"a", "b"}) {
		t.Fatalf("poll %+v, %v", p, err)
	}
	if _, err := s.GetPoll(ctx, tenant, "nope", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing poll: %v", err)
	}

	vote := func(voter string, options []string, at time.Time) bool {
		ok, err := s.StorePollVote(ctx, tenant, store.PollVote{PollID: "p1", Voter: voter, Options: options, VotedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	vote("111", []string{"a"}, at.Add(time.Minute))
	vote("111", []string{"b"}, at.Add(3*time.Minute))
	if vote("111", []string{"a"}, at.Add(2*time.Minute)) {
		t.Fatal("an older vote replaced a newer one")
	}
	vote("222", nil, at.Add(4*time.Minute))
	if ok, err := s.StorePollVote(ctx, tenant, store.PollVote{PollID: "unknown", Voter: "1", VotedAt: at}); err != nil || ok {
		t.Fatalf("vote for an unknown poll: %t, %v", ok, err)
	}
	votes, err := s.PollVotes(ctx, tenant, "p1")
	if err != nil || len(votes) != 2 || !slices.Equal(votes[0].Options, []string{"b"}) || votes[1].Options != nil {
		t.Fatalf("votes %+v, %v", votes, err)
	}
}
