package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// presenceWait bounds how long a last seen lookup waits for WhatsApp to answer the subscription.
var presenceWait = 5 * time.Second

type knownPresence struct {
	*events.Presence
	at time.Time
}

// lastPresence keeps the newest presence per contact JID, because WhatsApp answers a subscription
// once and later only on change, so a repeated lookup may get no new event.
var lastPresence sync.Map

// presenceWaiters maps a contact JID to the channel of the lookup waiting for its presence.
var presenceWaiters sync.Map

func recordPresence(v *events.Presence) {
	key := v.From.ToNonAD().String()
	lastPresence.Store(key, knownPresence{v, time.Now()})
	if ch, ok := presenceWaiters.Load(key); ok {
		select {
		case ch.(chan struct{}) <- struct{}{}:
		default:
		}
	}
}

// presenceKeys returns the contact's JID and its LID or phone number JID, since the answer may come from either.
func presenceKeys(client *bridgeClient, jid types.JID) []string {
	if other := counterpart(client, jid); !other.IsEmpty() {
		return []string{jid.String(), other.String()}
	}
	return []string{jid.String()}
}

type lastSeenRequest struct {
	Recipient string `json:"recipient"`
}

// lastSeen reports a contact's online state and last seen, as far as the contact's privacy settings allow.
func lastSeen(ctx context.Context, client *bridgeClient, req lastSeenRequest) (string, error) {
	jid, err := toJID(req.Recipient)
	if err == nil && (jid.User == "" || jid.Server == types.GroupServer) {
		err = errors.New("not a contact")
	}
	if err != nil {
		return "", fmt.Errorf("invalid recipient: %w", err)
	}
	return lookupPresence(ctx, client, jid.ToNonAD())
}

type typingRequest struct {
	ChatJID string `json:"chat_jid"`
	State   string `json:"state"`
}

// typingMedia lists the states of setTyping, with the chat state media each one shows.
var typingMedia = map[string]types.ChatPresenceMedia{"typing": types.ChatPresenceMediaText, "recording": types.ChatPresenceMediaAudio, "paused": ""}

// setTyping shows "typing…" or "recording audio…" in a chat, or stops it with state "paused".
func setTyping(ctx context.Context, client *bridgeClient, req typingRequest) (string, error) {
	chat, err := toJID(req.ChatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	if req.State == "paused" {
		if err := client.SendChatPresence(ctx, chat, types.ChatPresencePaused, ""); err != nil {
			return "", fmt.Errorf("error stopping typing: %w", err)
		}
		// The account went online for the indicator. Offline again, the phone gets notifications back.
		if err := client.SendPresence(ctx, types.PresenceUnavailable); err != nil {
			return "", fmt.Errorf("typing stopped but failed to go offline: %w", err)
		}
		return "typing stopped", nil
	}
	// WhatsApp shows a chat state only from an account that is online.
	if err := client.SendPresence(ctx, types.PresenceAvailable); err != nil {
		return "", fmt.Errorf("error going online: %w", err)
	}
	if err := client.SendChatPresence(ctx, chat, types.ChatPresenceComposing, typingMedia[req.State]); err != nil {
		return "", fmt.Errorf("error showing %s: %w", req.State, err)
	}
	return req.State + " shown", nil
}

// lookupPresence subscribes to a contact's presence, waits briefly for the answer and describes it.
func lookupPresence(ctx context.Context, client *bridgeClient, jid types.JID) (string, error) {
	keys := presenceKeys(client, jid)
	ch := make(chan struct{}, 1)
	for _, k := range keys {
		presenceWaiters.Store(k, ch)
	}
	defer func() {
		for _, k := range keys {
			presenceWaiters.CompareAndDelete(k, ch)
		}
	}()

	// WhatsApp sends presence only to an account that is online. Going offline again afterwards
	// lets the phone get notifications, which it does not while a linked device is online.
	if err := client.SendPresence(ctx, types.PresenceAvailable); err != nil {
		return "", fmt.Errorf("error going online: %w", err)
	}
	defer client.SendPresence(context.Background(), types.PresenceUnavailable)
	if err := client.SubscribePresence(ctx, jid); err != nil {
		return "", fmt.Errorf("error subscribing to presence: %w", err)
	}
	select {
	case <-ch:
	case <-time.After(presenceWait):
	case <-ctx.Done():
	}

	var newest knownPresence
	for _, k := range keys {
		if p, ok := lastPresence.Load(k); ok && p.(knownPresence).at.After(newest.at) {
			newest = p.(knownPresence)
		}
	}
	const layout = "2006-01-02 15:04:05"
	switch {
	case newest.Presence == nil:
		return "no presence received: the contact hides it, or WhatsApp did not answer in time", nil
	case !newest.Unavailable:
		return fmt.Sprintf("online (as of %s)", newest.at.Format(layout)), nil
	case newest.LastSeen.IsZero():
		return fmt.Sprintf("offline, last seen hidden (as of %s)", newest.at.Format(layout)), nil
	}
	return fmt.Sprintf("offline, last seen %s (as of %s)", newest.LastSeen.Local().Format(layout), newest.at.Format(layout)), nil
}
