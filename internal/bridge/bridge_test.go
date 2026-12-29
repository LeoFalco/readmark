package bridge_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/bridge"
	"github.com/LeoFalco/readmark/internal/bridge/bridgetest"
	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/LeoFalco/readmark/packages/whatsapp"
	"github.com/google/uuid"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

const (
	own   = "5511000000000"
	alice = "5511999990001"
	bob   = "5511999990002"
	group = "120363000000000001@g.us"
)

var (
	aliceJID = types.NewJID(alice, types.DefaultUserServer)
	groupJID = types.NewJID("120363000000000001", types.GroupServer)
)

type env struct {
	ctx    context.Context
	db     *dbtest.DB
	store  *store.Store
	svc    *bridge.Service
	tenant uuid.UUID
	other  uuid.UUID
	wa     *bridgetest.Fake
}

func setup(t *testing.T) *env {
	t.Helper()
	d := dbtest.Open(t)
	d.Reset(t)
	e := &env{ctx: context.Background(), db: d, store: store.New(d.App), wa: bridgetest.NewFake(own)}
	for _, id := range []*uuid.UUID{&e.tenant, &e.other} {
		if err := d.Admin.QueryRow(e.ctx, "INSERT INTO tenants DEFAULT VALUES RETURNING id").Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	e.svc = bridge.New(e.store, bridgetest.Clients{e.tenant: e.wa}, slog.New(slog.DiscardHandler))
	return e
}

func (e *env) emit(evt any) { e.svc.HandleEvent(e.tenant, e.wa, evt) }

func incoming(id string, from types.JID, chat types.JID, msg *waE2E.Message, at time.Time) *events.Message {
	return &events.Message{
		Info:    types.MessageInfo{ID: id, MessageSource: types.MessageSource{Chat: chat, Sender: from, IsGroup: chat.Server == types.GroupServer}, Timestamp: at},
		Message: msg,
	}
}

func text(s string) *waE2E.Message { return &waE2E.Message{Conversation: proto.String(s)} }

func (e *env) message(t *testing.T, chat, id string) store.Message {
	t.Helper()
	m, err := e.store.GetMessage(e.ctx, e.tenant, chat, id)
	if err != nil {
		t.Fatalf("message %s: %v", id, err)
	}
	return m
}

func TestIngestMessagesEditsRevokesAndReads(t *testing.T) {
	e := setup(t)
	e.wa.Contacts[aliceJID] = types.ContactInfo{Found: true, FullName: "Alice Liddell"}
	now := time.Now().Truncate(time.Second)

	e.emit(incoming("m1", aliceJID, aliceJID, text("hello"), now))
	img := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("look"), URL: proto.String("https://mmg.whatsapp.net/v/x.enc?oh=1"),
		MediaKey: []byte{1}, FileSHA256: []byte{2}, FileEncSHA256: []byte{3}, FileLength: proto.Uint64(5)}}
	e.emit(incoming("m2", aliceJID, aliceJID, img, now.Add(time.Second)))
	e.emit(incoming("empty", aliceJID, aliceJID, &waE2E.Message{}, now))

	chat, err := e.store.GetChat(e.ctx, e.tenant, aliceJID.String())
	if err != nil {
		t.Fatal(err)
	}
	if chat.Name != "Alice Liddell" || !chat.LastMessageTime.Equal(now.Add(time.Second)) {
		t.Fatalf("chat %+v", chat)
	}
	if m := e.message(t, aliceJID.String(), "m1"); m.Content != "hello" || m.Sender != alice || m.IsFromMe {
		t.Fatalf("m1 %+v", m)
	}
	if m := e.message(t, aliceJID.String(), "m2"); m.MediaType != "image" || m.Content != "look" || m.FileLength != 5 || len(m.MediaKey) != 1 {
		t.Fatalf("m2 %+v", m)
	}
	if _, err := e.store.GetMessage(e.ctx, e.tenant, aliceJID.String(), "empty"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stored an empty message: %v", err)
	}

	// An edit by the author changes the text; an edit by someone else does not.
	edit := func(id, by, newText string) *events.Message {
		from := types.NewJID(by, types.DefaultUserServer)
		return incoming("e-"+id+by, from, aliceJID, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
			Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: &waCommon.MessageKey{ID: proto.String(id)}, EditedMessage: text(newText),
		}}, now.Add(time.Minute))
	}
	e.emit(edit("m1", bob, "hijacked"))
	e.emit(edit("m1", alice, "hello, edited"))
	if m := e.message(t, aliceJID.String(), "m1"); m.Content != "hello, edited" || m.EditedAt == nil {
		t.Fatalf("edited m1 %+v", m)
	}
	e.emit(incoming("r1", aliceJID, aliceJID, &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_REVOKE.Enum(), Key: &waCommon.MessageKey{ID: proto.String("m2")},
	}}, now.Add(time.Minute)))
	if m := e.message(t, aliceJID.String(), "m2"); m.DeletedAt == nil || m.Content != "" || m.URL != "" {
		t.Fatalf("revoked m2 %+v", m)
	}

	// The owner reads the chat on the phone.
	unread, _ := e.store.UnreadChats(e.ctx, e.tenant, 10)
	if len(unread) != 1 {
		t.Fatalf("unread before receipt %+v", unread)
	}
	e.emit(&events.Receipt{MessageSource: types.MessageSource{Chat: aliceJID, IsFromMe: true}, Type: types.ReceiptTypeReadSelf, Timestamp: now.Add(time.Hour)})
	if unread, _ := e.store.UnreadChats(e.ctx, e.tenant, 10); len(unread) != 0 {
		t.Fatalf("unread after receipt %+v", unread)
	}

	// Another tenant's store saw none of it.
	if msgs, _ := e.store.ListMessages(e.ctx, e.other, store.MessageFilter{}); len(msgs) != 0 {
		t.Fatalf("other tenant sees %d messages", len(msgs))
	}
}

func TestIngestContactsGroupsAndHistory(t *testing.T) {
	e := setup(t)
	e.wa.Groups[groupJID] = &types.GroupInfo{GroupName: types.GroupName{Name: "Family"}}

	e.emit(&events.Contact{JID: aliceJID, Action: &waSyncAction.ContactAction{FullName: proto.String("Alice L"), FirstName: proto.String("Alice")}})
	e.emit(&events.PushName{JID: types.NewJID(bob, types.DefaultUserServer), NewPushName: "bobby"})
	e.emit(incoming("g1", aliceJID, groupJID, text("hi all"), time.Now()))
	if c, _ := e.store.GetChat(e.ctx, e.tenant, group); c.Name != "Family" {
		t.Fatalf("group chat name %q", c.Name)
	}
	e.emit(&events.GroupInfo{JID: groupJID, Name: &types.GroupName{Name: "Family 2"}})
	if c, _ := e.store.GetChat(e.ctx, e.tenant, group); c.Name != "Family 2" {
		t.Fatalf("renamed group %q", c.Name)
	}
	names, err := e.store.LookupNames(e.ctx, e.tenant, []string{aliceJID.String(), bob + "@s.whatsapp.net"})
	if err != nil {
		t.Fatal(err)
	}
	if names[aliceJID.String()].Contact != "Alice L" || names[bob+"@s.whatsapp.net"].Contact != "bobby" {
		t.Fatalf("names %+v", names)
	}

	newest := uint64(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC).Unix())
	hist := func(id string, ts uint64, fromMe bool) *waHistorySync.HistorySyncMsg {
		m := &waWeb.WebMessageInfo{Key: &waCommon.MessageKey{ID: proto.String(id), FromMe: proto.Bool(fromMe)}, Message: text("h " + id)}
		if ts != 0 {
			m.MessageTimestamp = proto.Uint64(ts)
		}
		return &waHistorySync.HistorySyncMsg{Message: m}
	}
	const carol = "5511999990003@s.whatsapp.net"
	e.emit(&events.HistorySync{Data: &waHistorySync.HistorySync{
		Pushnames: []*waHistorySync.Pushname{{ID: proto.String(carol), Pushname: proto.String("Carol")}},
		Conversations: []*waHistorySync.Conversation{{
			ID:       proto.String(carol),
			Messages: []*waHistorySync.HistorySyncMsg{hist("no-ts", 0, false), hist("b", newest, true), hist("a", newest-60, false)},
		}},
	}})
	msgs, _ := e.store.ListMessages(e.ctx, e.tenant, store.MessageFilter{ChatJID: carol, Ascending: true})
	if len(msgs) != 2 || msgs[0].Sender != "5511999990003" || msgs[1].Sender != own || !msgs[1].IsFromMe {
		t.Fatalf("history messages %+v", msgs)
	}
	if c, _ := e.store.GetChat(e.ctx, e.tenant, carol); c.LastMessageTime.Unix() != int64(newest) || c.Name != "5511999990003" {
		t.Fatalf("history chat %+v", c)
	}
	if n, _ := e.store.LookupNames(e.ctx, e.tenant, []string{carol}); n[carol].Contact != "Carol" {
		t.Fatalf("history push name %+v", n)
	}
}

func TestSendEditDeleteAndRead(t *testing.T) {
	e := setup(t)
	now := time.Now()
	e.emit(incoming("in1", aliceJID, aliceJID, text("question"), now.Add(-time.Minute)))

	out, err := e.svc.SendMessage(e.ctx, e.tenant, bridge.SendRequest{Recipient: alice, Message: "answer", ReplyTo: "in1", Mentions: []string{alice}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "SENT1") {
		t.Fatalf("result %q", out)
	}
	s := e.wa.SentMessages()[0]
	if s.To != aliceJID || s.Msg.GetExtendedTextMessage().GetContextInfo().GetStanzaID() != "in1" ||
		s.Msg.GetExtendedTextMessage().GetContextInfo().GetParticipant() != aliceJID.String() {
		t.Fatalf("sent %+v", s)
	}
	if m := e.message(t, aliceJID.String(), "SENT1"); !m.IsFromMe || m.Content != "answer" || m.Sender != own {
		t.Fatalf("stored sent message %+v", m)
	}

	if _, err := e.svc.Edit(e.ctx, e.tenant, aliceJID.String(), "in1", "x"); err == nil {
		t.Fatal("edited someone else's message")
	}
	if _, err := e.svc.Edit(e.ctx, e.tenant, aliceJID.String(), "SENT1", "better answer"); err != nil {
		t.Fatal(err)
	}
	if m := e.message(t, aliceJID.String(), "SENT1"); m.Content != "better answer" {
		t.Fatalf("after edit %+v", m)
	}
	if _, err := e.svc.Delete(e.ctx, e.tenant, aliceJID.String(), "SENT1"); err != nil {
		t.Fatal(err)
	}
	if m := e.message(t, aliceJID.String(), "SENT1"); m.DeletedAt == nil {
		t.Fatal("not deleted")
	}

	// The owner's message counts as reading what came before it; a newer one is unread.
	e.emit(incoming("in2", aliceJID, aliceJID, text("thanks"), time.Now().Add(time.Minute)))
	got, err := e.svc.MarkRead(e.ctx, e.tenant, aliceJID.String())
	if err != nil || got != "1 message(s) marked as read" || len(e.wa.Reads) != 1 || e.wa.Reads[0][0] != "in2" {
		t.Fatalf("MarkRead = %q, %v (reads %v)", got, err, e.wa.Reads)
	}

	if _, err := e.svc.React(e.ctx, e.tenant, aliceJID.String(), "in2", "👍"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SendMessage(e.ctx, e.other, bridge.SendRequest{Recipient: alice, Message: "x"}); !errors.Is(err, bridge.ErrNotConnected) {
		t.Fatalf("tenant without a session: err = %v", err)
	}
	if _, err := e.svc.SendMessage(e.ctx, e.tenant, bridge.SendRequest{Recipient: "abc", Message: "x"}); err == nil {
		t.Fatal("sent to an invalid recipient")
	}
}

func TestFilesMediaHistoryPollsAndNumbers(t *testing.T) {
	e := setup(t)
	ctx := e.ctx

	if _, err := e.svc.SendFile(ctx, e.tenant, bridge.FileRequest{Recipient: alice, Filename: "photo.PNG", Data: []byte("png"), Caption: "c"}); err != nil {
		t.Fatal(err)
	}
	img := e.wa.SentMessages()[0].Msg.GetImageMessage()
	if img == nil || img.GetMimetype() != "image/png" || img.GetCaption() != "c" || string(e.wa.Uploads[0]) != "png" {
		t.Fatalf("sent file %+v", e.wa.SentMessages()[0].Msg)
	}
	if _, err := e.svc.SendFile(ctx, e.tenant, bridge.FileRequest{Recipient: alice, Filename: "voice.ogg", Data: []byte("not ogg")}); err == nil {
		t.Fatal("sent a voice note that is not Ogg Opus")
	}
	if _, err := e.svc.SendFile(ctx, e.tenant, bridge.FileRequest{Recipient: alice, Filename: "report.pdf", Data: []byte("%PDF")}); err != nil {
		t.Fatal(err)
	}
	if doc := e.wa.SentMessages()[1].Msg.GetDocumentMessage(); doc.GetFileName() != "report.pdf" || doc.GetMimetype() != "application/pdf" {
		t.Fatalf("document %+v", doc)
	}

	// The stored media is downloaded on demand.
	e.wa.Media = []byte("jpeg bytes")
	e.emit(incoming("img", aliceJID, aliceJID, &waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: proto.String("https://mmg.whatsapp.net/v/x.enc"),
		MediaKey: []byte{1}, FileSHA256: []byte{2}, FileEncSHA256: []byte{3}, FileLength: proto.Uint64(10)}}, time.Now()))
	media, err := e.svc.DownloadMedia(ctx, e.tenant, aliceJID.String(), "img")
	if err != nil || string(media.Data) != "jpeg bytes" || media.Mimetype != "image/jpeg" || media.MediaType != "image" {
		t.Fatalf("media %+v, %v", media, err)
	}
	if _, err := e.svc.DownloadMedia(ctx, e.other, aliceJID.String(), "img"); !errors.Is(err, bridge.ErrNotConnected) {
		t.Fatalf("other tenant: %v", err)
	}

	// A history request waits for the phone's on-demand answer.
	e.wa.OnPeer = func() {
		e.emit(&events.HistorySync{Data: &waHistorySync.HistorySync{
			SyncType: waHistorySync.HistorySync_ON_DEMAND.Enum(),
			Conversations: []*waHistorySync.Conversation{{ID: proto.String(aliceJID.String()), Messages: []*waHistorySync.HistorySyncMsg{{
				Message: &waWeb.WebMessageInfo{Key: &waCommon.MessageKey{ID: proto.String("older")}, Message: text("older"),
					MessageTimestamp: proto.Uint64(uint64(time.Now().Add(-24 * time.Hour).Unix()))},
			}}}},
		}})
	}
	got, err := e.svc.RequestHistory(ctx, e.tenant, aliceJID.String(), 0)
	if err != nil || got != "1 older message(s) stored" {
		t.Fatalf("RequestHistory = %q, %v", got, err)
	}

	// A poll sent through Readmark decodes the votes.
	e.wa.Groups[groupJID] = &types.GroupInfo{GroupName: types.GroupName{Name: "Family"}, Participants: []types.GroupParticipant{
		{JID: aliceJID}, {JID: types.NewJID(bob, types.DefaultUserServer)}}}
	out, err := e.svc.SendPoll(ctx, e.tenant, group, "Pizza?", []string{"yes", "no"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	pollID := strings.TrimSuffix(strings.TrimPrefix(out, "poll sent (id "), ")")
	e.wa.Vote = &waE2E.PollVoteMessage{SelectedOptions: [][]byte{whatsmeow.HashPollOptions([]string{"no"})[0]}}
	e.emit(incoming("v1", aliceJID, groupJID, &waE2E.Message{PollUpdateMessage: &waE2E.PollUpdateMessage{
		PollCreationMessageKey: &waCommon.MessageKey{ID: proto.String(pollID)}}}, time.Now()))
	votes, err := e.svc.PollVotes(ctx, e.tenant, group, "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(votes, `(5511999990001): ["no"]`) || !strings.Contains(votes, "not voted yet: 1\n (5511999990002)") {
		t.Fatalf("votes:\n%s", votes)
	}

	created, err := e.svc.CreateGroup(ctx, e.tenant, "Trip", []string{alice})
	if err != nil || !strings.HasPrefix(created, "created group Trip (120") {
		t.Fatalf("CreateGroup = %q, %v", created, err)
	}

	if link, err := e.svc.GroupInviteLink(ctx, e.tenant, group, false); err != nil || link != "https://chat.whatsapp.com/"+groupJID.User {
		t.Fatalf("GroupInviteLink = %q, %v", link, err)
	}
	if out, err := e.svc.SetGroupPhoto(ctx, e.tenant, group, "/9j/AA=="); err != nil || out != "photo set for group "+group || len(e.wa.Photos[groupJID]) != 4 {
		t.Fatalf("SetGroupPhoto = %q, %v; photos %v", out, err, e.wa.Photos)
	}

	if out, err := e.svc.SetGroupDescription(ctx, e.tenant, group, "Trip plans"); err != nil || out != "description set for group "+group || e.wa.Topics[groupJID] != "Trip plans" {
		t.Fatalf("SetGroupDescription = %q, %v; topics %v", out, err, e.wa.Topics)
	}

	if out, err := e.svc.LeaveGroup(ctx, e.tenant, group); err != nil || out != "left group "+group || !slices.Equal(e.wa.Left, []types.JID{groupJID}) {
		t.Fatalf("LeaveGroup = %q, %v; left %v", out, err, e.wa.Left)
	}

	numbers, err := e.svc.CheckNumbers(ctx, e.tenant, []string{"+55 11 99999-0001", "5511000000009"})
	if err != nil || numbers != "5511999990001: on WhatsApp as 5511999990001@s.whatsapp.net\n5511000000009: not on WhatsApp" {
		t.Fatalf("CheckNumbers = %q, %v", numbers, err)
	}
	if _, err := e.svc.SetTyping(ctx, e.tenant, alice, "dancing"); err == nil {
		t.Fatal("accepted an unknown typing state")
	}
	if _, err := e.svc.SetTyping(ctx, e.tenant, alice, whatsapp.TypingPaused); err != nil {
		t.Fatal(err)
	}
}

func TestSendGuardRefusesEverySendKind(t *testing.T) {
	e := setup(t)
	chat := aliceJID.String()
	// Before the guard is set: a message from Alice and one of the owner's, for the sends that act
	// on a stored message.
	e.emit(incoming("in1", aliceJID, aliceJID, text("question"), time.Now().Add(-time.Minute)))
	if _, err := e.svc.SendMessage(e.ctx, e.tenant, bridge.SendRequest{Recipient: alice, Message: "answer"}); err != nil {
		t.Fatal(err)
	}
	before := e.wa.SentMessages()

	limit := errors.New("rate limit reached: at most 0 sends per day")
	e.svc.SetSendGuard(func(_ context.Context, tenant uuid.UUID) error {
		if tenant != e.tenant {
			t.Errorf("guard asked for tenant %s", tenant)
		}
		return limit
	})
	sends := map[string]func() (string, error){
		"SendMessage": func() (string, error) {
			return e.svc.SendMessage(e.ctx, e.tenant, bridge.SendRequest{Recipient: alice, Message: "x"})
		},
		"SendFile": func() (string, error) {
			return e.svc.SendFile(e.ctx, e.tenant, bridge.FileRequest{Recipient: alice, Filename: "a.pdf", Data: []byte("x")})
		},
		"SendPoll": func() (string, error) { return e.svc.SendPoll(e.ctx, e.tenant, alice, "q", []string{"a", "b"}, 1) },
		"Forward":  func() (string, error) { return e.svc.Forward(e.ctx, e.tenant, chat, "in1", bob) },
		"React":    func() (string, error) { return e.svc.React(e.ctx, e.tenant, chat, "in1", "👍") },
		"Edit":     func() (string, error) { return e.svc.Edit(e.ctx, e.tenant, chat, "SENT1", "edited") },
		"Delete":   func() (string, error) { return e.svc.Delete(e.ctx, e.tenant, chat, "SENT1") },
	}
	for name, send := range sends {
		if out, err := send(); !errors.Is(err, limit) {
			t.Errorf("%s = %q, %v, want the guard's error", name, out, err)
		}
	}
	if after := e.wa.SentMessages(); len(after) != len(before) {
		t.Errorf("%d messages reached WhatsApp past the guard", len(after)-len(before))
	}
	// The refused edit and delete left the stored message as it was.
	if m := e.message(t, chat, "SENT1"); m.Content != "answer" || m.DeletedAt != nil {
		t.Errorf("stored message after the refused edit and delete: %+v", m)
	}
}
