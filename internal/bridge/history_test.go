//go:build upstream

package bridge

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/LeoFalco/hub/internal/bridgeapi"

	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// onDemandAnswer is the phone's answer to a history request: an ON_DEMAND sync of one conversation.
func onDemandAnswer(chat string, msgs ...*waHistorySync.HistorySyncMsg) *events.HistorySync {
	data := historySync(chat, msgs...)
	data.SyncType = waHistorySync.HistorySync_ON_DEMAND.Enum()
	return &events.HistorySync{Data: data}
}

func TestRequestHistoryRoute(t *testing.T) {
	rt := newRouteTester(t)
	const chat = "5511999@s.whatsapp.net"
	anchor := time.Date(2026, 3, 1, 12, 0, 0, 0, time.Local)
	rt.ms.StoreChat(chat, "Ana", anchor)
	putMessage(rt.ms.db, storedMessage{ID: "newer", ChatJID: chat, Sender: "5511999", Content: "b", Timestamp: anchor.Add(time.Hour), IsFromMe: false})
	putMessage(rt.ms.db, storedMessage{ID: "anchor", ChatJID: chat, Sender: "5511999", Content: "a", Timestamp: anchor, IsFromMe: true})

	rt.expectBadRequest("/api/request_history", `{`, `{}`)
	rt.expect("/api/request_history", `{"chat_jid":"@s.whatsapp.net"}`, false, "invalid chat_jid")
	rt.expect("/api/request_history", `{"chat_jid":"5511000@s.whatsapp.net"}`, false, "no stored message")

	// The phone answers with two older messages and one already stored.
	rt.api.onPeerSend = func() {
		handleHistorySync(rt.client, onDemandAnswer(chat,
			historyMsg("old1", uint64(anchor.Add(-2*time.Hour).Unix())),
			historyMsg("old2", uint64(anchor.Add(-time.Hour).Unix())),
			historyMsg("anchor", uint64(anchor.Unix())),
		))
	}
	rt.expect("/api/request_history", `{"chat_jid":"`+chat+`"}`, true, "2 older message(s) stored")
	req := rt.api.peerSent[0].GetProtocolMessage().GetPeerDataOperationRequestMessage().GetHistorySyncOnDemandRequest()
	if req.GetChatJID() != chat || req.GetOldestMsgID() != "anchor" || !req.GetOldestMsgFromMe() || req.GetOnDemandMsgCount() != 50 ||
		req.GetOldestMsgTimestampMS() != anchor.Unix() {
		t.Errorf("request = %v, want the oldest stored message as anchor and 50 messages", req)
	}

	rt.api.onPeerSend = nil
	rt.api.sendErr = errors.New("offline")
	rt.expect("/api/request_history", `{"chat_jid":"`+chat+`","count":10}`, false, "error sending history request: offline")
	// The failed request does not keep the chat busy.
	defer func(d time.Duration) { historyAnswerTimeout = d }(historyAnswerTimeout)
	historyAnswerTimeout = time.Millisecond
	rt.api.sendErr = nil
	rt.expect("/api/request_history", `{"chat_jid":"`+chat+`"}`, true, "did not answer")
}

func TestRequestChatHistoryLIDChat(t *testing.T) {
	client, api := newTestClient(t)
	ms := client.Messages
	lid := types.JID{User: "777", Server: types.HiddenUserServer}
	pn := types.JID{User: "5511777", Server: types.DefaultUserServer}
	if err := client.Store.LIDs.PutLIDMapping(context.Background(), lid, pn); err != nil {
		t.Fatal(err)
	}
	anchor := time.Date(2026, 3, 1, 12, 0, 0, 0, time.Local)
	ms.StoreChat(lid.String(), "Eve", anchor)
	putMessage(ms.db, storedMessage{ID: "anchor", ChatJID: lid.String(), Sender: "777", Content: "a", Timestamp: anchor, IsFromMe: false})

	// The answer comes under the phone number the request named.
	api.onPeerSend = func() {
		handleHistorySync(client, onDemandAnswer(pn.String(), historyMsg("old", uint64(anchor.Add(-time.Hour).Unix()))))
	}
	msg, err := requestChatHistory(context.Background(), client, bridgeapi.HistoryRequest{ChatJID: lid.String(), Count: 20})
	if err != nil || msg != "1 older message(s) stored" {
		t.Errorf("result = %q %v", msg, err)
	}
	req := api.peerSent[0].GetProtocolMessage().GetPeerDataOperationRequestMessage().GetHistorySyncOnDemandRequest()
	if req.GetChatJID() != pn.String() || req.GetOnDemandMsgCount() != 20 {
		t.Errorf("request = %v, want the phone-number JID", req)
	}
	var stored string
	if err := ms.db.QueryRow("SELECT chat_jid FROM messages WHERE id = 'old'").Scan(&stored); err != nil || stored != lid.String() {
		t.Errorf("answer stored under %q (%v), want the LID chat", stored, err)
	}
}

func TestRequestChatHistoryWithoutAnswer(t *testing.T) {
	client, api := newTestClient(t)
	ms := client.Messages
	chat := types.JID{User: "120", Server: types.GroupServer}
	ms.StoreChat(chat.String(), "Group", time.Now())
	putMessage(ms.db, storedMessage{ID: "anchor", ChatJID: chat.String(), Sender: "5511", Content: "a", Timestamp: time.Now(), IsFromMe: false})
	defer func(d time.Duration) { historyAnswerTimeout = d }(historyAnswerTimeout)
	historyAnswerTimeout = 10 * time.Millisecond

	req := bridgeapi.HistoryRequest{ChatJID: chat.String()}
	if msg, err := requestChatHistory(context.Background(), client, req); err != nil || msg != "history request sent, but the phone did not answer within 10ms (it must be online)" {
		t.Errorf("timeout result = %q %v", msg, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := requestChatHistory(ctx, client, req); err == nil || err.Error() != "history request canceled before the phone answered" {
		t.Errorf("canceled result = %v", err)
	}

	sent, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	api.onPeerSend = func() { close(sent); <-release }
	go func() {
		defer close(done)
		requestChatHistory(context.Background(), client, req)
	}()
	<-sent
	if _, err := requestChatHistory(context.Background(), client, req); err == nil || err.Error() != "a history request for 120@g.us is already waiting for the phone" {
		t.Errorf("busy result = %v", err)
	}
	close(release)
	<-done
}

// A sync that is not an answer to a request keeps the chat it names and does not answer the request,
// even when it names the phone number a LID chat's request was sent under.
func TestHistorySyncIgnoresRequestOutsideOnDemand(t *testing.T) {
	client, api := newTestClient(t)
	ms := client.Messages
	lid := types.JID{User: "777", Server: types.HiddenUserServer}
	pn := types.JID{User: "5511777", Server: types.DefaultUserServer}
	if err := client.Store.LIDs.PutLIDMapping(context.Background(), lid, pn); err != nil {
		t.Fatal(err)
	}
	ms.StoreChat(lid.String(), "Eve", time.Now())
	putMessage(ms.db, storedMessage{ID: "anchor", ChatJID: lid.String(), Sender: "777", Content: "a", Timestamp: time.Now(), IsFromMe: false})
	defer func(d time.Duration) { historyAnswerTimeout = d }(historyAnswerTimeout)
	historyAnswerTimeout = 50 * time.Millisecond
	api.onPeerSend = func() {
		handleHistorySync(client, &events.HistorySync{Data: historySync(pn.String(), historyMsg("a", 1700000000))})
	}

	msg, err := requestChatHistory(context.Background(), client, bridgeapi.HistoryRequest{ChatJID: lid.String()})
	var n int
	ms.db.QueryRow("SELECT COUNT(*) FROM messages WHERE chat_jid = ? AND id = 'a'", pn.String()).Scan(&n)
	if err != nil || !strings.Contains(msg, "did not answer") || n != 1 {
		t.Errorf("result %q %v, stored under %s: %d; want no answer and the message under the phone number", msg, err, pn, n)
	}
}
