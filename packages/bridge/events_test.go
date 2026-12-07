package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"go.mau.fi/whatsmeow/types"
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

func historySync(chat string, msgs ...*waHistorySync.HistorySyncMsg) *waHistorySync.HistorySync {
	return &waHistorySync.HistorySync{Conversations: []*waHistorySync.Conversation{{ID: proto.String(chat), Messages: msgs}}}
}

func textMessage(id, sender, text string) *events.Message {
	jid := types.JID{User: sender, Server: types.DefaultUserServer}
	return &events.Message{
		Info: types.MessageInfo{
			ID:            id,
			MessageSource: types.MessageSource{Chat: jid, Sender: jid},
			Timestamp:     time.Date(2026, 2, 1, 9, 0, 0, 0, time.Local),
		},
		Message: &waE2E.Message{Conversation: proto.String(text)},
	}
}

func TestExtractTextContent(t *testing.T) {
	for _, c := range []struct {
		msg  *waE2E.Message
		want string
	}{
		{nil, ""},
		{&waE2E.Message{}, ""},
		{&waE2E.Message{Conversation: proto.String("a")}, "a"},
		{&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("b")}}, "b"},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("c")}}, "c"},
		{&waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: proto.String("d")}}, "d"},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: proto.String("e")}}, "e"},
	} {
		if got := extractTextContent(c.msg); got != c.want {
			t.Errorf("extractTextContent(%v) = %q, want %q", c.msg, got, c.want)
		}
	}
}

func TestExtractMediaInfo(t *testing.T) {
	for _, c := range []struct {
		msg            *waE2E.Message
		kind, filename string
	}{
		{nil, "", ""},
		{&waE2E.Message{Conversation: proto.String("x")}, "", ""},
		{&waE2E.Message{ImageMessage: &waE2E.ImageMessage{URL: proto.String("u")}}, "image", "image_*.jpg"},
		{&waE2E.Message{VideoMessage: &waE2E.VideoMessage{URL: proto.String("u")}}, "video", "video_*.mp4"},
		{&waE2E.Message{AudioMessage: &waE2E.AudioMessage{URL: proto.String("u")}}, "audio", "audio_*.ogg"},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{URL: proto.String("u"), FileName: proto.String("r.pdf")}}, "document", "r.pdf"},
		{&waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{URL: proto.String("u")}}, "document", "document_*"},
	} {
		kind, filename, url, _, _, _, _ := extractMediaInfo(c.msg)
		if ok, _ := filepath.Match(c.filename, filename); kind != c.kind || !ok {
			t.Errorf("extractMediaInfo(%v) = %q %q, want %q %q", c.msg, kind, filename, c.kind, c.filename)
		}
		if kind != "" && url != "u" {
			t.Errorf("url = %q, want u", url)
		}
	}
}

func TestHandleMessage(t *testing.T) {
	ms := newTestStore(t)
	client, _ := newTestClient(t)
	logger, buf := captureLogger()

	handleMessage(client, ms, textMessage("t1", "5511999", "hello"), logger)
	img := textMessage("i1", "5511999", "")
	img.Info.IsFromMe = true
	img.Message = &waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Caption: proto.String("look"), URL: proto.String("https://mmg.whatsapp.net/x"),
		MediaKey: []byte("k"), FileSHA256: []byte("s"), FileEncSHA256: []byte("e"), FileLength: proto.Uint64(9),
	}}
	handleMessage(client, ms, img, logger)
	fwd := textMessage("f1", "5511999", "")
	fwd.Message = &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{
		Text: proto.String("fwd"), ContextInfo: &waE2E.ContextInfo{IsForwarded: proto.Bool(true), ForwardingScore: proto.Uint32(2)},
	}}
	handleMessage(client, ms, fwd, logger)
	// A message without text or media (a reaction, for example) stores the chat but no message.
	empty := textMessage("r1", "5511777", "")
	empty.Message = &waE2E.Message{}
	handleMessage(client, ms, empty, logger)

	rows, err := ms.db.Query("SELECT id, content, is_from_me, media_type, file_length, COALESCE(forwarding_score, 0) FROM messages ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id, content, mediaType string
		var mine bool
		var length, score int
		if err := rows.Scan(&id, &content, &mine, &mediaType, &length, &score); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s|%s|%t|%s|%d|%d", id, content, mine, mediaType, length, score))
	}
	want := []string{"f1|fwd|false||0|2", "i1|look|true|image|9|0", "t1|hello|false||0|0"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("messages = %v, want %v", got, want)
	}
	var chats int
	ms.db.QueryRow("SELECT COUNT(*) FROM chats").Scan(&chats)
	if chats != 2 {
		t.Errorf("chats = %d, want 2", chats)
	}

	ms.db.Exec("DROP TABLE messages")
	ms.db.Exec("DROP TABLE chats")
	handleMessage(client, ms, textMessage("t2", "5511999", "again"), logger)
	for _, want := range []string{"Failed to store chat", "Failed to store message"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log misses %q", want)
		}
	}
}

func pollVote(pollID, voter, voterAlt string, at time.Time) *events.Message {
	msg := textMessage("v-"+voter, voter, "")
	msg.Info.Chat = types.JID{User: "123-poll", Server: types.GroupServer}
	msg.Info.SenderAlt = types.JID{User: voterAlt, Server: types.DefaultUserServer}
	msg.Info.Timestamp = at
	msg.Message = &waE2E.Message{PollUpdateMessage: &waE2E.PollUpdateMessage{
		PollCreationMessageKey: &waCommon.MessageKey{ID: proto.String(pollID)},
	}}
	return msg
}

func protocolMessage(sender types.JID, chat types.JID, fromMe bool, pm *waE2E.ProtocolMessage) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			ID:            "p-" + pm.GetKey().GetID(),
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsFromMe: fromMe},
			Timestamp:     time.Date(2026, 2, 1, 10, 0, 0, 0, time.Local),
		},
		Message: &waE2E.Message{ProtocolMessage: pm},
	}
}

func editOf(id, text string) *waE2E.ProtocolMessage {
	return &waE2E.ProtocolMessage{
		Type: waE2E.ProtocolMessage_MESSAGE_EDIT.Enum(), Key: &waCommon.MessageKey{ID: proto.String(id)},
		EditedMessage: &waE2E.Message{Conversation: proto.String(text)}, TimestampMS: proto.Int64(1767261600000),
	}
}

func revokeOf(id string) *waE2E.ProtocolMessage {
	return &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_REVOKE.Enum(), Key: &waCommon.MessageKey{ID: proto.String(id)}}
}

func TestHandleMessageAppliesEditsAndRevokes(t *testing.T) {
	ms := newTestStore(t)
	client, _ := newTestClient(t)
	logger, buf := captureLogger()
	lid := types.JID{User: "777", Server: types.HiddenUserServer}
	pn := types.JID{User: "5511777", Server: types.DefaultUserServer}
	if err := client.Store.LIDs.PutLIDMapping(context.Background(), lid, pn); err != nil {
		t.Fatal(err)
	}
	group := types.JID{User: "120", Server: types.GroupServer}
	ts := time.Date(2026, 2, 1, 9, 0, 0, 0, time.Local)
	ms.StoreChat(pn.String(), "Ana", ts)
	ms.StoreChat(group.String(), "Team", ts)
	ms.StoreMessage("a", pn.String(), "5511777", "typo", ts, false, "", "", "", nil, nil, nil, 0)
	ms.StoreMessage("b", group.String(), "777", "oops", ts, false, "image", "b.jpg", "https://mmg.whatsapp.net/b", []byte("k"), nil, nil, 3)
	ms.StoreMessage("c", group.String(), "5511888", "keep", ts, false, "", "", "", nil, nil, nil, 0)
	ms.StoreMessage("d", pn.String(), ownNumber, "mine", ts, true, "", "", "", nil, nil, nil, 0)
	row := func(id string) string {
		var content, url string
		var edited, deleted bool
		ms.db.QueryRow("SELECT content, COALESCE(url, ''), edited_at IS NOT NULL, deleted_at IS NOT NULL FROM messages WHERE id = ?", id).Scan(&content, &url, &edited, &deleted)
		return fmt.Sprintf("%s|%s|%t|%t", content, url, edited, deleted)
	}

	// The row is keyed by phone number while the edit arrives addressed by LID, in the chat and in the sender.
	handleMessage(client, ms, protocolMessage(lid, lid, false, editOf("a", "fixed")), logger)
	// The row is keyed by LID while the revoke names the author by phone number.
	handleMessage(client, ms, protocolMessage(pn, group, false, revokeOf("b")), logger)
	// Someone who is not the author (a group admin, for example) cannot change the message.
	handleMessage(client, ms, protocolMessage(lid, group, false, revokeOf("c")), logger)
	handleMessage(client, ms, protocolMessage(lid, lid, false, editOf("d", "hijack")), logger)
	// The owner's edit from the phone.
	own := types.JID{User: ownNumber, Server: types.DefaultUserServer}
	handleMessage(client, ms, protocolMessage(own, pn, true, editOf("d", "mine, fixed")), logger)

	for id, want := range map[string]string{
		"a": "fixed||true|false",
		"b": "||false|true",
		"c": "keep||false|false",
		"d": "mine, fixed||true|false",
	} {
		if got := row(id); got != want {
			t.Errorf("message %s = %s, want %s", id, got, want)
		}
	}
	var chats int
	ms.db.QueryRow("SELECT COUNT(*) FROM chats").Scan(&chats)
	if chats != 2 {
		t.Errorf("chats = %d, an edit or revoke must not create a chat", chats)
	}

	// History sync delivers the original again: the edited text and the deletion stay.
	ms.StoreMessage("a", pn.String(), "5511777", "typo", ts, false, "", "", "", nil, nil, nil, 0)
	ms.StoreMessage("b", group.String(), "777", "oops", ts, false, "image", "b.jpg", "https://mmg.whatsapp.net/b", []byte("k"), nil, nil, 3)
	if a, b := row("a"), row("b"); a != "fixed||true|false" || b != "||false|true" {
		t.Errorf("after redelivery a = %s, b = %s", a, b)
	}

	ms.db.Exec("DROP TABLE messages")
	handleMessage(client, ms, protocolMessage(lid, lid, false, revokeOf("a")), logger)
	if !strings.Contains(buf.String(), "Failed to apply REVOKE of a") {
		t.Errorf("log misses the failed revoke: %q", buf)
	}
}

func TestStorePollVote(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	logger, buf := captureLogger()
	if _, err := ms.db.Exec("INSERT INTO polls (id, chat_jid, question, options, created_at) VALUES ('p1', '123-poll@g.us', 'Lunch?', '[\"Yes\",\"No\"]', ?)", time.Now()); err != nil {
		t.Fatal(err)
	}
	vote := func(options ...string) {
		api.vote = &waE2E.PollVoteMessage{SelectedOptions: whatsmeow.HashPollOptions(options)}
	}
	stored := func(poll, voter string) string {
		var opts string
		ms.db.QueryRow("SELECT options FROM poll_votes WHERE poll_id = ? AND voter = ?", poll, voter).Scan(&opts)
		return opts
	}
	t0 := time.Date(2026, 2, 1, 9, 0, 0, 0, time.Local)

	vote("No")
	handleMessage(client, ms, pollVote("p1", "901", "5511999", t0), logger)
	if got := stored("p1", "901"); got != `["No"]` {
		t.Errorf("vote = %s, want [\"No\"]", got)
	}
	// A vote delivered late (older timestamp) does not replace the newer one.
	vote("Yes")
	handleMessage(client, ms, pollVote("p1", "901", "5511999", t0.Add(-time.Minute)), logger)
	if got := stored("p1", "901"); got != `["No"]` {
		t.Errorf("vote = %s after an older vote, want [\"No\"]", got)
	}
	handleMessage(client, ms, pollVote("p1", "901", "5511999", t0.Add(time.Minute)), logger)
	if got := stored("p1", "901"); got != `["Yes"]` {
		t.Errorf("vote = %s after a newer vote, want [\"Yes\"]", got)
	}
	// A vote on a poll the bridge did not send is stored without option names.
	handleMessage(client, ms, pollVote("unknown", "902", "", t0), logger)
	if got := stored("unknown", "902"); got != "null" {
		t.Errorf("vote on unknown poll = %s, want null", got)
	}

	api.voteErr = errors.New("no secret")
	handleMessage(client, ms, pollVote("p1", "903", "", t0), logger)
	if got := stored("p1", "903"); got != "" || !strings.Contains(buf.String(), "Failed to decrypt poll vote") {
		t.Errorf("vote that cannot be decrypted stored %q, log %q", got, buf.String())
	}
	api.voteErr = nil
	ms.db.Exec("DROP TABLE poll_votes")
	handleMessage(client, ms, pollVote("p1", "904", "", t0), logger)
	if !strings.Contains(buf.String(), "Failed to store poll vote") {
		t.Errorf("log misses the store failure: %q", buf.String())
	}
}

func TestGetChatName(t *testing.T) {
	ms := newTestStore(t)
	client, api := newTestClient(t)
	ctx := context.Background()
	person := types.JID{User: "5511999", Server: types.DefaultUserServer}
	name := func(jid types.JID, conv *waHistorySync.Conversation, sender string) string {
		return GetChatName(client, ms, jid, jid.String(), conv, sender, waLog.Noop)
	}

	if got := name(person, nil, ""); got != "5511999" {
		t.Errorf("unknown contact = %q, want the number", got)
	}
	if got := name(person, nil, "5511888"); got != "5511888" {
		t.Errorf("unknown contact with sender = %q, want the sender", got)
	}
	if err := client.Store.Contacts.PutContactName(ctx, person, "Ana", "Ana Silva"); err != nil {
		t.Fatal(err)
	}
	// A stored fallback (the number) is replaced by the contact name.
	ms.StoreChat(person.String(), "5511999", time.Now())
	if got := name(person, nil, ""); got != "Ana Silva" {
		t.Errorf("contact = %q, want Ana Silva", got)
	}
	ms.StoreChat(person.String(), "Ana (work)", time.Now())
	if got := name(person, nil, ""); got != "Ana (work)" {
		t.Errorf("stored name = %q, want Ana (work)", got)
	}

	g1 := types.JID{User: "111-name-test", Server: types.GroupServer}
	if got := name(g1, &waHistorySync.Conversation{DisplayName: proto.String("Display")}, ""); got != "Display" {
		t.Errorf("display name = %q", got)
	}
	if got := name(g1, &waHistorySync.Conversation{Name: proto.String("Named")}, ""); got != "Named" {
		t.Errorf("conversation name = %q", got)
	}

	g2 := types.JID{User: "222-name-test", Server: types.GroupServer}
	api.groupInfo = &types.GroupInfo{GroupName: types.GroupName{Name: "From network"}}
	if got := name(g2, nil, ""); got != "From network" {
		t.Errorf("network name = %q", got)
	}

	// One network lookup per group per run: the second miss falls back without calling again.
	g3 := types.JID{User: "333-name-test", Server: types.GroupServer}
	api.groupInfo, api.groupErr = nil, errors.New("not in group")
	calls := api.groupCalls
	for range 2 {
		if got := name(g3, nil, ""); got != "Group 333-name-test" {
			t.Errorf("fallback = %q", got)
		}
	}
	if api.groupCalls != calls+1 {
		t.Errorf("group lookups = %d, want 1", api.groupCalls-calls)
	}
}

func TestHistorySyncSkipsAndAttributesMessages(t *testing.T) {
	ms := newTestStore(t)
	client, _ := newTestClient(t)
	const chat = "120-hist@g.us"
	ms.StoreChat(chat, "History group", time.Unix(1, 0))
	ts := uint64(1700000000)

	mine := historyMsg("mine", ts)
	mine.Message.Key.FromMe = proto.Bool(true)
	other := historyMsg("other", ts)
	other.Message.Key.Participant = proto.String("5511777@s.whatsapp.net")
	noKey := historyMsg("no-key", ts)
	noKey.Message.Key = nil // stored with an empty ID, sent by the chat
	empty := historyMsg("empty", ts)
	empty.Message.Message = &waE2E.Message{}
	media := historyMsg("media", ts)
	media.Message.Message = &waE2E.Message{AudioMessage: &waE2E.AudioMessage{URL: proto.String("u"), ContextInfo: &waE2E.ContextInfo{ForwardingScore: proto.Uint32(7)}}}
	noTime := historyMsg("no-time", ts)
	noTime.Message.MessageTimestamp = nil

	sync := &events.HistorySync{Data: &waHistorySync.HistorySync{Conversations: []*waHistorySync.Conversation{
		{}, // no ID
		{ID: proto.String("1:x@s.whatsapp.net")},
		{ID: proto.String("5511555@s.whatsapp.net"), Messages: []*waHistorySync.HistorySyncMsg{historyMsg("x", 0)}}, // no timestamp at all
		{ID: proto.String(chat), Messages: []*waHistorySync.HistorySyncMsg{nil, {}, mine, other, noKey, empty, media, noTime, historyMsg("plain", ts)}},
	}}}
	handleHistorySync(client, ms, sync, waLog.Noop)

	rows, err := ms.db.Query("SELECT id, sender, is_from_me FROM messages ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id, sender string
		var fromMe bool
		rows.Scan(&id, &sender, &fromMe)
		got = append(got, fmt.Sprintf("%s:%s:%t", id, sender, fromMe))
	}
	want := ":120-hist:false,media:120-hist:false,mine:" + ownNumber + ":true,other:5511777@s.whatsapp.net:false,plain:120-hist:false"
	if strings.Join(got, ",") != want {
		t.Errorf("messages = %v\nwant %s", got, want)
	}
	var score int
	if ms.db.QueryRow("SELECT forwarding_score FROM messages WHERE id = 'media'").Scan(&score); score != 7 {
		t.Errorf("forwarding score = %d, want 7", score)
	}
	var chats int
	ms.db.QueryRow("SELECT COUNT(*) FROM chats").Scan(&chats)
	if chats != 1 {
		t.Errorf("chats = %d, want only the conversation with timestamps", chats)
	}
}

func TestHistorySyncStorageErrors(t *testing.T) {
	ms := newTestStore(t)
	client, _ := newTestClient(t)
	logger, buf := captureLogger()
	const chat = "5511444@s.whatsapp.net"
	ms.StoreChat(chat, "Bia", time.Unix(1, 0))
	ms.db.Exec("DROP TABLE messages")
	handleHistorySync(client, ms, &events.HistorySync{Data: historySync(chat, historyMsg("a", 1700000000))}, logger)
	if !strings.Contains(buf.String(), "Failed to store history message") || !strings.Contains(buf.String(), "Stored 0 messages") {
		t.Errorf("log = %q", buf.String())
	}
	ms.db.Exec("DROP TABLE chats")
	handleHistorySync(client, ms, &events.HistorySync{Data: historySync(chat, historyMsg("a", 1700000000))}, logger)
	if !strings.Contains(buf.String(), "Failed to store history chat") {
		t.Errorf("log = %q", buf.String())
	}
}
