package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/LeoFalco/whatsapp-mcp/packages/bridgeapi"
	"github.com/LeoFalco/whatsapp-mcp/packages/whatsapp"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

var presenceWait = 5 * time.Second

type knownPresence struct {
	*events.Presence
	at time.Time
}

func recordPresence(client *bridgeClient, v *events.Presence) {
	key := v.From.ToNonAD().String()
	client.lastPresence.Store(key, knownPresence{v, time.Now()})
	if ch, ok := client.presenceWaiters.Load(key); ok {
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

// lastSeen reports a contact's online state and last seen, as far as the contact's privacy settings allow.
func lastSeen(ctx context.Context, client *bridgeClient, req bridgeapi.LastSeenRequest) (string, error) {
	jid, err := whatsapp.ToJID(req.Recipient)
	if err == nil && (jid.User == "" || jid.Server == types.GroupServer) {
		err = errors.New("not a contact")
	}
	if err != nil {
		return "", fmt.Errorf("invalid recipient: %w", err)
	}
	return lookupPresence(ctx, client, jid.ToNonAD())
}

func setTyping(ctx context.Context, client *bridgeClient, req bridgeapi.TypingRequest) (string, error) {
	chat, err := whatsapp.ToJID(req.ChatJID)
	if err != nil {
		return "", fmt.Errorf("invalid chat_jid: %w", err)
	}
	if req.State == bridgeapi.TypingPaused {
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
	media := types.ChatPresenceMediaText
	if req.State == bridgeapi.TypingAudio {
		media = types.ChatPresenceMediaAudio
	}
	if err := client.SendChatPresence(ctx, chat, types.ChatPresenceComposing, media); err != nil {
		return "", fmt.Errorf("error showing %s: %w", req.State, err)
	}
	return req.State + " shown", nil
}

func lookupPresence(ctx context.Context, client *bridgeClient, jid types.JID) (string, error) {
	keys := presenceKeys(client, jid)
	ch := make(chan struct{}, 1)
	for _, k := range keys {
		client.presenceWaiters.Store(k, ch)
	}
	defer func() {
		for _, k := range keys {
			client.presenceWaiters.CompareAndDelete(k, ch)
		}
	}()

	// WhatsApp sends presence only to an account that is online. Going offline again afterwards
	// lets the phone get notifications, which it does not while a linked device is online.
	if err := client.SendPresence(ctx, types.PresenceAvailable); err != nil {
		return "", fmt.Errorf("error going online: %w", err)
	}
	defer func() {
		if err := client.SendPresence(context.Background(), types.PresenceUnavailable); err != nil {
			appLog.Warnf("Failed to go offline after a presence lookup: %v", err)
		}
	}()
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
		if p, ok := client.lastPresence.Load(k); ok && p.(knownPresence).at.After(newest.at) {
			newest = p.(knownPresence)
		}
	}
	const layout = time.DateTime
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
