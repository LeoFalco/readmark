package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/packages/bridgeapi"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waVnameCert"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const testToken = "secret"

type routeTester struct {
	t       *testing.T
	handler http.Handler
	ms      *MessageStore
	client  *bridgeClient
	api     *fakeAPI
}

func newRouteTester(t *testing.T) *routeTester {
	client, api := newTestClient(t)
	ms := client.Messages
	return &routeTester{t: t, handler: newRESTHandler(client, testToken), ms: ms, client: client, api: api}
}

func (rt *routeTester) call(method, path, body string) (int, string) {
	rt.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// expect checks a JSON result in the /api/send format.
func (rt *routeTester) expect(path, body string, wantOK bool, wantMessage string) {
	rt.t.Helper()
	code, out := rt.call("POST", path, body)
	var res bridgeapi.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		rt.t.Errorf("%s %s: status %d, body %q", path, body, code, out)
		return
	}
	wantCode := http.StatusOK
	if !wantOK {
		wantCode = http.StatusInternalServerError
	}
	if code != wantCode || res.Success != wantOK || !strings.Contains(res.Message, wantMessage) {
		rt.t.Errorf("%s %s: %d %+v, want %d success=%t with %q", path, body, code, res, wantCode, wantOK, wantMessage)
	}
}

// expectBadRequest checks a request refused before any work.
func (rt *routeTester) expectBadRequest(path string, bodies ...string) {
	rt.t.Helper()
	for _, body := range bodies {
		if code, out := rt.call("POST", path, body); code != http.StatusBadRequest {
			rt.t.Errorf("%s %s: %d %q, want 400", path, body, code, out)
		}
	}
}

func TestHealthRouteNeedsNoToken(t *testing.T) {
	rt := newRouteTester(t)
	rt.api.loggedIn = false
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, httptest.NewRequest("GET", "/api/health", nil))
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"connected":true,"logged_in":false}` {
		t.Errorf("health = %d %s", rec.Code, rec.Body)
	}
}

func TestSendRoute(t *testing.T) {
	rt := newRouteTester(t)
	rt.expectBadRequest("/api/send", `{`, `{"message":"hi"}`, `{"recipient":"5511999"}`)
	rt.expect("/api/send", `{"recipient":"5511999","message":"hi"}`, true, "Message sent to 5511999")
	if len(rt.api.sent) != 1 || rt.api.sent[0].msg.GetConversation() != "hi" {
		t.Errorf("sent = %v", rt.api.sent)
	}
	rt.api.connected = false
	rt.expect("/api/send", `{"recipient":"5511999","message":"hi"}`, false, "not connected to WhatsApp")
}

func TestForwardRoute(t *testing.T) {
	rt := newRouteTester(t)
	rt.ms.StoreChat(mediaChat, "Ana", time.Now())
	putMessage(rt.ms.db, storedMessage{ID: "t1", ChatJID: mediaChat, Sender: "5511999", Content: "news", Timestamp: time.Now(), IsFromMe: false})
	rt.expectBadRequest("/api/forward", `{`, `{"message_id":"t1","chat_jid":"`+mediaChat+`"}`, `{"chat_jid":"`+mediaChat+`","recipient":"5511888"}`)
	rt.expect("/api/forward", `{"message_id":"t1","chat_jid":"`+mediaChat+`","recipient":"5511888"}`, true, "Message forwarded to 5511888")
	if len(rt.api.sent) != 1 || !rt.api.sent[0].msg.GetExtendedTextMessage().GetContextInfo().GetIsForwarded() {
		t.Errorf("sent = %v", rt.api.sent)
	}
	rt.expect("/api/forward", `{"message_id":"nope","chat_jid":"`+mediaChat+`","recipient":"5511888"}`, false, "message not found: nope")
}

func TestReactRoute(t *testing.T) {
	rt := newRouteTester(t)
	const chat = "5511999@s.whatsapp.net"
	rt.ms.StoreChat(chat, "Ana", time.Now())
	putMessage(rt.ms.db, storedMessage{ID: "m1", ChatJID: chat, Sender: "5511999", Content: "hi", Timestamp: time.Now(), IsFromMe: false})
	rt.ms.StoreChat("@s.whatsapp.net", "", time.Now())
	putMessage(rt.ms.db, storedMessage{ID: "m2", ChatJID: "@s.whatsapp.net", Sender: "x", Content: "hi", Timestamp: time.Now(), IsFromMe: false})

	rt.expectBadRequest("/api/react", `{`, `{"chat_jid":"`+chat+`"}`, `{"message_id":"m1"}`)
	rt.expect("/api/react", `{"chat_jid":"`+chat+`","message_id":"nope","emoji":"👍"}`, false, "message not found: nope")
	rt.expect("/api/react", `{"chat_jid":"@s.whatsapp.net","message_id":"m2","emoji":"👍"}`, false, "invalid chat_jid")
	rt.expect("/api/react", `{"chat_jid":"`+chat+`","message_id":"m1","emoji":"👍"}`, true, "reaction sent")
	r := rt.api.sent[0].msg.GetReactionMessage()
	if r.GetText() != "👍" || r.GetKey().GetID() != "m1" || r.GetKey().GetParticipant() != chat || rt.api.sent[0].to.String() != chat {
		t.Errorf("reaction = %v", r)
	}
	rt.api.sendErr = errors.New("offline")
	rt.expect("/api/react", `{"chat_jid":"`+chat+`","message_id":"m1","emoji":""}`, false, "error sending reaction: offline")
	rt.api.sendErr, rt.api.connected = nil, false
	rt.expect("/api/react", `{"chat_jid":"`+chat+`","message_id":"m1","emoji":""}`, false, "not connected to WhatsApp")
	if _, out := rt.call("POST", "/api/react", `{"chat_jid":"`+chat+`","message_id":"nope","emoji":""}`); strings.Contains(out, "not connected") {
		t.Errorf("a failure unrelated to the connection blames it: %s", out)
	}
}

// Every body the MCP server recorded must reach a route here and pass its validation.
func TestDecodesEveryRequestOfTheMCPServer(t *testing.T) {
	raw, err := os.ReadFile("../mcp/testdata/golden/calls.json")
	if err != nil {
		t.Fatal(err)
	}
	var calls []struct {
		Posts []struct {
			Path string          `json:"path"`
			JSON json.RawMessage `json:"json"`
		} `json:"posts"`
	}
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatal(err)
	}
	defer func(p, h time.Duration) { presenceWait, historyAnswerTimeout = p, h }(presenceWait, historyAnswerTimeout)
	presenceWait, historyAnswerTimeout = time.Millisecond, time.Millisecond
	rt := newRouteTester(t)
	posts := 0
	for _, c := range calls {
		for _, p := range c.Posts {
			posts++
			// get_poll_votes without arguments is recorded too, and the bridge refuses it.
			refused := p.Path == "poll_votes" && string(p.JSON) == "{}"
			if code, out := rt.call("POST", "/api/"+p.Path, string(p.JSON)); code == http.StatusNotFound || (code == http.StatusBadRequest) != refused {
				t.Errorf("/api/%s %s: %d %q", p.Path, p.JSON, code, out)
			}
		}
	}
	if posts == 0 {
		t.Fatal("no recorded posts")
	}
}

func TestMarkReadRoute(t *testing.T) {
	rt := newRouteTester(t)
	const direct = "5511999@s.whatsapp.net"
	const group = "120-read@g.us"
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.Local)
	for _, chat := range []string{direct, group} {
		rt.ms.StoreChat(chat, "c", base)
		rt.ms.MarkChatRead(chat, base)
	}
	store := func(id, chat, sender string, minute int) {
		if err := putMessage(rt.ms.db, storedMessage{ID: id, ChatJID: chat, Sender: sender, Content: "hi", Timestamp: base.Add(time.Duration(minute) * time.Minute), IsFromMe: false}); err != nil {
			t.Fatal(err)
		}
	}
	store("old", direct, "5511999", -1)
	store("d1", direct, "5511999", 1)
	store("d2", direct, "5511999", 2)
	store("g1", group, "5511777", 3)
	store("g2", group, "5511888", 4)

	rt.expectBadRequest("/api/mark_read", `{`, `{}`)
	rt.expect("/api/mark_read", `{"chat_jid":"1:x@s.whatsapp.net"}`, false, "invalid chat_jid")

	rt.expect("/api/mark_read", `{"chat_jid":"`+direct+`"}`, true, "2 message(s) marked as read")
	if c := rt.api.markRead; len(c) != 1 || strings.Join(c[0].ids, ",") != "d1,d2" || !c[0].sender.IsEmpty() {
		t.Errorf("mark read calls = %+v", c)
	}
	var lastRead time.Time
	rt.ms.db.QueryRow("SELECT last_read FROM chats WHERE jid = ?", direct).Scan(&lastRead)
	if !lastRead.Equal(base.Add(2 * time.Minute)) {
		t.Errorf("last_read = %v, want the newest marked message", lastRead)
	}
	rt.expect("/api/mark_read", `{"chat_jid":"`+direct+`"}`, true, "0 message(s) marked as read")

	// In a group each receipt names the sender.
	rt.api.markRead = nil
	rt.expect("/api/mark_read", `{"chat_jid":"`+group+`"}`, true, "2 message(s) marked as read")
	senders := map[string]bool{}
	for _, c := range rt.api.markRead {
		senders[c.sender.String()] = true
	}
	if !senders["5511777@s.whatsapp.net"] || !senders["5511888@s.whatsapp.net"] {
		t.Errorf("receipt senders = %v", senders)
	}

	store("d3", direct, "5511999", 5)
	rt.api.markReadErr = errors.New("offline")
	rt.expect("/api/mark_read", `{"chat_jid":"`+direct+`"}`, false, "error marking as read: offline")
	rt.api.markReadErr = nil

	if _, err := rt.ms.db.Exec("CREATE TRIGGER no_read BEFORE UPDATE ON chats BEGIN SELECT RAISE(FAIL, 'read only'); END"); err != nil {
		t.Fatal(err)
	}
	rt.expect("/api/mark_read", `{"chat_jid":"`+direct+`"}`, false, "failed to save read state")

	rt.ms.db.Exec("DROP TABLE messages")
	rt.expect("/api/mark_read", `{"chat_jid":"`+direct+`"}`, false, "database error")
}

func TestGroupAddRoute(t *testing.T) {
	rt := newRouteTester(t)
	const group = "120-add@g.us"
	rt.expectBadRequest("/api/group_add", `{`, `{"group_jid":"`+group+`"}`, `{"participants":["5511999"]}`)
	rt.expect("/api/group_add", `{"group_jid":"5511999@s.whatsapp.net","participants":["5511999"]}`, false, "invalid group_jid")
	rt.expect("/api/group_add", `{"group_jid":"`+group+`","participants":["1:x@s.whatsapp.net"]}`, false, "invalid participant")

	rt.api.addResult = []types.GroupParticipant{{JID: types.JID{User: "5511999", Server: types.DefaultUserServer}}}
	rt.expect("/api/group_add", `{"group_jid":"`+group+`","participants":["5511999"]}`, true, "1 participant(s) added")
	if len(rt.api.added) != 1 || rt.api.added[0].String() != "5511999@s.whatsapp.net" {
		t.Errorf("added = %v", rt.api.added)
	}

	rt.api.addResult = []types.GroupParticipant{{JID: types.JID{User: "5511888", Server: types.DefaultUserServer}, Error: 403}}
	rt.expect("/api/group_add", `{"group_jid":"`+group+`","participants":["5511888"]}`, false, "not added: 5511888@s.whatsapp.net (error 403)")
	rt.api.addErr = errors.New("not admin")
	rt.expect("/api/group_add", `{"group_jid":"`+group+`","participants":["5511888"]}`, false, "error adding participants: not admin")
}

func TestGroupCreateRoute(t *testing.T) {
	rt := newRouteTester(t)
	rt.expectBadRequest("/api/group_create", `{`, `{}`, `{"name":"Team"}`, `{"participants":["5511888"]}`)
	rt.expect("/api/group_create", `{"name":"Team","participants":["5511888"]}`, true, "created group Team (120-new@g.us)")
	if len(rt.api.created) != 1 || rt.api.created[0].Name != "Team" || rt.api.created[0].Participants[0].User != "5511888" {
		t.Errorf("created = %+v", rt.api.created)
	}
	rt.api.createErr = errors.New("rate limited")
	rt.expect("/api/group_create", `{"name":"Team","participants":["5511888"]}`, false, "error creating group: rate limited")
}

func TestGroupInviteAndPhotoRoutes(t *testing.T) {
	rt := newRouteTester(t)
	const group = "120-team@g.us"
	rt.expectBadRequest("/api/group_invite", `{`, `{}`)
	rt.expect("/api/group_invite", `{"group_jid":"`+group+`"}`, true, "https://chat.whatsapp.com/120-team")
	rt.expectBadRequest("/api/group_photo", `{`, `{}`, `{"group_jid":"`+group+`"}`)
	rt.expect("/api/group_photo", `{"group_jid":"`+group+`","photo_base64":"/9j/AA=="}`, true, "photo set for group "+group)
	if string(rt.api.photo) != "\xff\xd8\xff\x00" {
		t.Errorf("photo = %x", rt.api.photo)
	}
	rt.expectBadRequest("/api/group_description", `{`, `{}`)
	rt.expect("/api/group_description", `{"group_jid":"`+group+`","description":" Team "}`, true, "description set for group "+group)
	if rt.api.topic != "Team" {
		t.Errorf("topic = %q", rt.api.topic)
	}
}

func TestGroupLeaveRoute(t *testing.T) {
	rt := newRouteTester(t)
	const group = "120-leave@g.us"
	rt.expectBadRequest("/api/group_leave", `{`, `{}`)
	rt.expect("/api/group_leave", `{"group_jid":"5511999@s.whatsapp.net"}`, false, "invalid group_jid")
	rt.expect("/api/group_leave", `{"group_jid":"`+group+`"}`, true, "left group "+group)
	if len(rt.api.left) != 1 || rt.api.left[0].String() != group {
		t.Errorf("left = %v", rt.api.left)
	}
	rt.api.leaveErr = errors.New("not a participant")
	rt.expect("/api/group_leave", `{"group_jid":"`+group+`"}`, false, "error leaving group: not a participant")
}

func TestPollRoute(t *testing.T) {
	rt := newRouteTester(t)
	rt.expectBadRequest("/api/poll", `{`, `{"chat_jid":"120@g.us","question":"Q","options":["a"]}`, `{"chat_jid":"120@g.us","options":["a","b"]}`,
		`{"chat_jid":"120@g.us","question":"Q","options":["1","2","3","4","5","6","7","8","9","10","11","12","13"]}`)
	rt.expect("/api/poll", `{"chat_jid":"1:x@s.whatsapp.net","question":"Q","options":["a","b"]}`, false, "invalid chat_jid")

	rt.api.sendResp = whatsmeow.SendResponse{ID: "poll1", Timestamp: time.Now()}
	rt.expect("/api/poll", `{"chat_jid":"120-poll@g.us","question":"Lunch?","options":["Yes","No"],"selectable_count":1}`, true, "poll sent (id poll1)")
	var chat, question, options string
	rt.ms.db.QueryRow("SELECT chat_jid, question, options FROM polls WHERE id = 'poll1'").Scan(&chat, &question, &options)
	if chat != "120-poll@g.us" || question != "Lunch?" || options != `["Yes","No"]` {
		t.Errorf("stored poll = %s %s %s", chat, question, options)
	}
	if p := rt.api.sent[0].msg.GetPollCreationMessage(); p.GetName() != "Lunch?" || p.GetSelectableOptionsCount() != 1 {
		t.Errorf("poll message = %v", p)
	}

	rt.ms.db.Exec("DROP TABLE polls")
	rt.expect("/api/poll", `{"chat_jid":"120-poll@g.us","question":"Q","options":["a","b"]}`, false, "but not saved")
	rt.api.sendErr = errors.New("offline")
	rt.expect("/api/poll", `{"chat_jid":"120-poll@g.us","question":"Q","options":["a","b"]}`, false, "error sending poll: offline")
}

func TestPollVotesRoute(t *testing.T) {
	rt := newRouteTester(t)
	ctx := context.Background()
	const group = "120-votes@g.us"
	pn := func(u string) types.JID { return types.JID{User: u, Server: types.DefaultUserServer} }
	lid := func(u string) types.JID { return types.JID{User: u, Server: types.HiddenUserServer} }
	rt.client.Store.Contacts.PutContactName(ctx, pn("5511001"), "Ana", "Ana Silva")
	rt.client.Store.Contacts.PutPushName(ctx, pn("5511002"), "Bruno")
	rt.client.Store.LIDs.PutLIDMapping(ctx, lid("902"), pn("5511002"))
	rt.client.Store.Contacts.PutContactName(ctx, pn("5511004"), "Daniel", "Daniel Lima")

	now := time.Now()
	rt.ms.db.Exec("INSERT INTO polls VALUES ('old', ?, 'Old?', '[]', ?), ('p1', ?, 'Lunch?', '[\"Yes\",\"No\"]', ?)", group, now.Add(-time.Hour), group, now)
	rt.ms.db.Exec(`INSERT INTO poll_votes VALUES ('p1', '901', '5511001', '["Yes"]', ?), ('p1', '902', '', '["No"]', ?), ('p1', '903', '5511003', 'null', ?)`, now, now.Add(time.Second), now.Add(2*time.Second))
	rt.api.groupInfo = &types.GroupInfo{Participants: []types.GroupParticipant{
		{JID: lid("901"), PhoneNumber: pn("5511001")},
		{JID: lid("904"), PhoneNumber: pn("5511004")},
		{JID: lid("905")},
		{JID: lid(ownLID)},
	}}

	rt.expectBadRequest("/api/poll_votes", `{`, `{}`)
	rt.expect("/api/poll_votes", `{"poll_id":"nope"}`, false, "no poll sent by the bridge")

	// Without poll_id, the chat's latest poll.
	want := "Lunch?\npoll p1, 3 vote(s)\n" +
		"Ana Silva (5511001): [\"Yes\"]\n" +
		"Bruno (5511002): [\"No\"]\n" +
		" (5511003): (vote withdrawn)\n\n" +
		"not voted yet: 2\nDaniel Lima (5511004)\n (905)"
	rt.expect("/api/poll_votes", `{"chat_jid":"`+group+`"}`, true, want)

	// Without group info the list of who has not voted is left out.
	rt.api.groupInfo = nil
	code, out := rt.call("POST", "/api/poll_votes", `{"poll_id":"old"}`)
	if code != 200 || !strings.Contains(out, "poll old, 0 vote(s)") || strings.Contains(out, "not voted") {
		t.Errorf("old poll = %d %s", code, out)
	}

	rt.ms.db.Exec("DROP TABLE poll_votes")
	rt.expect("/api/poll_votes", `{"poll_id":"p1"}`, false, "error reading votes")
}

func TestGroupInfoRoute(t *testing.T) {
	rt := newRouteTester(t)
	ctx := context.Background()
	pn := types.JID{User: "5511001", Server: types.DefaultUserServer}
	rt.client.Store.Contacts.PutContactName(ctx, pn, "Ana", "Ana Silva")
	rt.api.groupInfo = &types.GroupInfo{GroupName: types.GroupName{Name: "Team"}, Participants: []types.GroupParticipant{
		{JID: types.JID{User: "901", Server: types.HiddenUserServer}, PhoneNumber: pn},
		{JID: types.JID{User: "905", Server: types.HiddenUserServer}},
	}}

	rt.expectBadRequest("/api/group_info", `{`, `{}`)
	rt.expect("/api/group_info", `{"group_jid":"5511001@s.whatsapp.net"}`, false, "invalid group_jid")
	rt.expect("/api/group_info", `{"group_jid":"120-info@g.us"}`, true, "Team: 2 participant(s)\nAna Silva (5511001)\n (905)")
	rt.api.groupInfo, rt.api.groupErr = nil, errors.New("forbidden")
	rt.expect("/api/group_info", `{"group_jid":"120-info@g.us"}`, false, "error getting group info: forbidden")
}

func TestCheckNumbersRoute(t *testing.T) {
	rt := newRouteTester(t)
	pn := func(u string) types.JID { return types.JID{User: u, Server: types.DefaultUserServer} }
	rt.api.onWhatsApp = []types.IsOnWhatsAppResponse{
		// WhatsApp resolves the number without the ninth digit to the one with it, and answers with the LID.
		{Query: "+551199990000", IsIn: true, JID: types.JID{User: "901", Server: types.HiddenUserServer}, PhoneNumber: pn("5511999990000")},
		{Query: "+5511888880000", IsIn: true, JID: pn("5511888880000"), VerifiedName: &types.VerifiedName{
			Details:       &waVnameCert.VerifiedNameCertificate_Details{VerifiedName: proto.String("Acme")},
			VerifiedLevel: "high",
		}},
		{Query: "+5511777770000", IsIn: false},
	}

	rt.expectBadRequest("/api/check_numbers", `{`, `{}`, `{"phones":[]}`)
	rt.expect("/api/check_numbers", `{"phones":["55 11 abc"]}`, false, `invalid phone number "55 11 abc"`)
	rt.expect("/api/check_numbers", `{"phones":["+"]}`, false, "invalid phone number")
	if len(rt.api.queried) != 0 {
		t.Errorf("invalid input reached WhatsApp: %v", rt.api.queried)
	}

	rt.expect("/api/check_numbers", `{"phones":["+55 (11) 9999-0000","5511888880000","5511777770000","5511666660000"]}`, true,
		"551199990000: on WhatsApp as 5511999990000@s.whatsapp.net\n"+
			`5511888880000: on WhatsApp as 5511888880000@s.whatsapp.net, business "Acme" (verified level: high)`+"\n"+
			"5511777770000: not on WhatsApp\n"+
			"5511666660000: not on WhatsApp")
	if want := "+551199990000,+5511888880000,+5511777770000,+5511666660000"; strings.Join(rt.api.queried, ",") != want {
		t.Errorf("queried %v, want %s", rt.api.queried, want)
	}

	rt.api.onWhatsApp, rt.api.onWhatsAppErr = nil, errors.New("timed out")
	rt.expect("/api/check_numbers", `{"phones":["5511"]}`, false, "error checking numbers: timed out")
}

func TestDownloadRoute(t *testing.T) {
	rt := newRouteTester(t)
	storeMedia(t, rt.ms, "img", mediaChat, "image")
	rt.api.download = func(whatsmeow.DownloadableMessage) ([]byte, error) { return []byte("jpg"), nil }

	rt.expectBadRequest("/api/download", `{`, `{"message_id":"img"}`)

	code, out := rt.call("POST", "/api/download", `{"message_id":"img","chat_jid":"`+mediaChat+`"}`)
	var res bridgeapi.Result
	json.Unmarshal([]byte(out), &res)
	if code != 200 || !res.Success || filepath.Base(res.Message) != "img_file.bin" {
		t.Fatalf("download = %d %s", code, out)
	}
	if data, _ := os.ReadFile(res.Message); string(data) != "jpg" || !filepath.IsAbs(res.Message) {
		t.Errorf("file %s = %q", res.Message, data)
	}

	code, out = rt.call("POST", "/api/download", `{"message_id":"nope","chat_jid":"`+mediaChat+`"}`)
	json.Unmarshal([]byte(out), &res)
	if code != 500 || res.Success || !strings.Contains(res.Message, "message not found: nope") {
		t.Errorf("missing download = %d %s", code, out)
	}
}

func TestEditAndDeleteRoutes(t *testing.T) {
	rt := newRouteTester(t)
	const chat = "5511999@s.whatsapp.net"
	rt.ms.StoreChat(chat, "Ana", time.Now())
	store := func(id string, age time.Duration, mine bool, mediaType string) {
		putMessage(rt.ms.db, storedMessage{ID: id, ChatJID: chat, Sender: ownNumber, Content: "text " + id, Timestamp: time.Now().Add(-age), IsFromMe: mine, mediaInfo: mediaInfo{Type: mediaType}})
	}
	store("own", 0, true, "")
	store("own2", 0, true, "")
	store("theirs", 0, false, "")
	store("img", 0, true, "image")
	store("hour", time.Hour, true, "")
	store("ancient", 61*time.Hour, true, "")
	rt.ms.StoreChat("@s.whatsapp.net", "", time.Now())
	putMessage(rt.ms.db, storedMessage{ID: "bad", ChatJID: "@s.whatsapp.net", Sender: "x", Content: "hi", Timestamp: time.Now(), IsFromMe: true})
	body := func(id, text string) string {
		return `{"chat_jid":"` + chat + `","message_id":"` + id + `","message":"` + text + `"}`
	}
	ref := func(id string) string { return `{"chat_jid":"` + chat + `","message_id":"` + id + `"}` }
	stored := func(id string) (content string, edited, deleted bool) {
		rt.ms.db.QueryRow("SELECT content, edited_at IS NOT NULL, deleted_at IS NOT NULL FROM messages WHERE id = ?", id).Scan(&content, &edited, &deleted)
		return
	}

	rt.expectBadRequest("/api/edit", `{`, `{"chat_jid":"`+chat+`","message_id":"own"}`, `{"message_id":"own","message":"x"}`)
	rt.expect("/api/edit", body("nope", "x"), false, "message not found: nope")
	rt.expect("/api/edit", `{"chat_jid":"@s.whatsapp.net","message_id":"bad","message":"x"}`, false, "invalid chat_jid")
	rt.expect("/api/edit", body("theirs", "x"), false, "only your own messages")
	rt.expect("/api/edit", body("img", "x"), false, "only text messages")
	rt.expect("/api/edit", body("hour", "x"), false, "older than 15 minutes")
	rt.expect("/api/edit", body("own", "fixed"), true, "message edited")
	if pm := rt.api.sent[0].msg.GetProtocolMessage(); pm.GetKey().GetID() != "own" || pm.GetEditedMessage().GetConversation() != "fixed" || rt.api.sent[0].to.String() != chat {
		t.Errorf("edit = %v to %v", pm, rt.api.sent[0].to)
	}
	if content, edited, _ := stored("own"); content != "fixed" || !edited {
		t.Errorf("edited row = %q edited=%t", content, edited)
	}

	rt.expectBadRequest("/api/delete", `{`, `{"chat_jid":"`+chat+`"}`, `{"message_id":"own"}`)
	rt.expect("/api/delete", ref("theirs"), false, "only your own messages")
	rt.expect("/api/delete", ref("ancient"), false, "older than 60 hours")
	rt.expect("/api/delete", ref("hour"), true, "message deleted")
	if pm := rt.api.sent[1].msg.GetProtocolMessage(); pm.GetType() != waE2E.ProtocolMessage_REVOKE || pm.GetKey().GetID() != "hour" {
		t.Errorf("revoke = %v", pm)
	}
	if content, _, deleted := stored("hour"); content != "" || !deleted {
		t.Errorf("deleted row = %q deleted=%t", content, deleted)
	}
	rt.expect("/api/delete", ref("hour"), false, "already deleted")
	rt.expect("/api/edit", body("hour", "x"), false, "already deleted")

	// Saving the change can fail after WhatsApp accepted it: the caller must know the store is behind.
	rt.ms.db.Exec("CREATE TRIGGER no_update BEFORE UPDATE ON messages BEGIN SELECT RAISE(ABORT, 'read only'); END")
	rt.expect("/api/edit", body("own2", "x"), false, "edited on WhatsApp but failed to save")
	rt.expect("/api/delete", ref("own2"), false, "deleted on WhatsApp but failed to save")

	rt.api.sendErr = errors.New("offline")
	rt.expect("/api/edit", body("own2", "x"), false, "error sending edit: offline")
	rt.expect("/api/delete", ref("own2"), false, "error sending delete: offline")
}
