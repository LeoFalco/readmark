//go:build upstream

package bridge

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

func TestTypingRoute(t *testing.T) {
	rt := newRouteTester(t)
	const chat = "5511999@s.whatsapp.net"
	rt.expectBadRequest("/api/typing", `{`, `{"state":"typing"}`, `{"chat_jid":"`+chat+`"}`, `{"chat_jid":"`+chat+`","state":"dancing"}`)
	rt.expect("/api/typing", `{"chat_jid":"1:x@s.whatsapp.net","state":"typing"}`, false, "invalid chat_jid")

	rt.expect("/api/typing", `{"chat_jid":"5511999","state":"typing"}`, true, "typing shown")
	rt.expect("/api/typing", `{"chat_jid":"`+chat+`","state":"recording"}`, true, "recording shown")
	rt.expect("/api/typing", `{"chat_jid":"`+chat+`","state":"paused"}`, true, "typing stopped")
	wantStates := chat + " composing |" + chat + " composing audio|" + chat + " paused "
	wantPresences := []types.Presence{types.PresenceAvailable, types.PresenceAvailable, types.PresenceUnavailable}
	if got := strings.Join(rt.api.chatStates, "|"); got != wantStates || !slices.Equal(rt.api.presences, wantPresences) {
		t.Errorf("chat states %q, presences %v", got, rt.api.presences)
	}

	rt.api.presenceErr = errors.New("no push name")
	rt.expect("/api/typing", `{"chat_jid":"`+chat+`","state":"typing"}`, false, "error going online: no push name")
	rt.expect("/api/typing", `{"chat_jid":"`+chat+`","state":"paused"}`, false, "typing stopped but failed to go offline")
	rt.api.presenceErr, rt.api.chatStateErr = nil, errors.New("offline")
	rt.expect("/api/typing", `{"chat_jid":"`+chat+`","state":"typing"}`, false, "error showing typing: offline")
	rt.expect("/api/typing", `{"chat_jid":"`+chat+`","state":"paused"}`, false, "error stopping typing: offline")
}

func TestLastSeenRoute(t *testing.T) {
	rt := newRouteTester(t)
	defer func(d time.Duration) { presenceWait = d }(presenceWait)
	presenceWait = 10 * time.Millisecond
	pn := types.JID{User: "5511321", Server: types.DefaultUserServer}
	lid := types.JID{User: "321", Server: types.HiddenUserServer}
	if err := rt.client.Store.LIDs.PutLIDMapping(context.Background(), lid, pn); err != nil {
		t.Fatal(err)
	}

	rt.expectBadRequest("/api/last_seen", `{`, `{}`)
	rt.expect("/api/last_seen", `{"recipient":"120-x@g.us"}`, false, "invalid recipient: not a contact")
	rt.expect("/api/last_seen", `{"recipient":"1:x@s.whatsapp.net"}`, false, "invalid recipient")

	// Nothing arrives in time for a contact never seen before.
	rt.expect("/api/last_seen", `{"recipient":"5511654"}`, true, "no presence received")

	// The answer comes from the LID of a contact asked for by phone number, and wakes the lookup long before the wait ends.
	presenceWait = time.Minute
	seen := time.Date(2026, 3, 1, 9, 30, 0, 0, time.Local)
	answer := events.Presence{From: types.JID{User: lid.User, Server: lid.Server, Device: 2}, Unavailable: true, LastSeen: seen}
	handle := eventHandler(rt.client)
	rt.api.onSubscribe = func(types.JID) { p := answer; handle(&p) }
	rt.expect("/api/last_seen", `{"recipient":"5511321"}`, true, "offline, last seen 2026-03-01 09:30:00 (as of ")
	answer.LastSeen = time.Time{}
	rt.expect("/api/last_seen", `{"recipient":"321@lid"}`, true, "offline, last seen hidden")
	answer.Unavailable = false
	rt.expect("/api/last_seen", `{"recipient":"5511321"}`, true, "online (as of ")
	if rt.api.subscribed[0].String() != "5511654@s.whatsapp.net" || rt.api.subscribed[2].String() != "321@lid" {
		t.Errorf("subscribed = %v", rt.api.subscribed)
	}
	// Every lookup goes online for the answer and offline again afterwards.
	available := []types.Presence{types.PresenceAvailable, types.PresenceUnavailable}
	if !slices.Equal(rt.api.presences, slices.Repeat(available, 4)) {
		t.Errorf("presences = %v", rt.api.presences)
	}

	// WhatsApp does not repeat an unchanged presence, so a later lookup answers from what it said before.
	rt.api.onSubscribe = nil
	presenceWait = 10 * time.Millisecond
	rt.expect("/api/last_seen", `{"recipient":"5511321"}`, true, "online (as of ")

	rt.api.subscribeErr = errors.New("no token")
	rt.expect("/api/last_seen", `{"recipient":"5511321"}`, false, "error subscribing to presence: no token")
	rt.api.presenceErr = errors.New("no push name")
	rt.expect("/api/last_seen", `{"recipient":"5511321"}`, false, "error going online: no push name")
}
