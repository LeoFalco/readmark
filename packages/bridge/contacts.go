package main

import (
	"context"
	"fmt"

	"github.com/LeoFalco/readmark/packages/bridgeapi"
	"github.com/LeoFalco/readmark/packages/whatsapp"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// ownJID is empty after a logout, when the ID is nil. The send that follows fails with an error
// instead of a panic here.
func ownJID(client *bridgeClient) types.JID {
	if id := client.Store.ID; id != nil {
		return id.ToNonAD()
	}
	return types.EmptyJID
}

// senderJID returns the full JID of a sender from messages.db, which stores only the user part.
// The server (@lid or phone number) comes from the session's LID map.
func senderJID(client *bridgeClient, sender string, isFromMe bool) types.JID {
	if isFromMe {
		return ownJID(client)
	}
	lid := types.JID{User: sender, Server: types.HiddenUserServer}
	if !counterpart(client, lid).IsEmpty() {
		return lid
	}
	return types.JID{User: sender, Server: types.DefaultUserServer}
}

// counterpart returns the same account under its other address (the LID of a phone number JID and
// the reverse), or an empty JID when the session does not know the mapping.
func counterpart(client *bridgeClient, jid types.JID) types.JID {
	ctx := context.Background()
	var other types.JID
	switch jid.Server {
	case types.HiddenUserServer:
		other, _ = client.Store.LIDs.GetPNForLID(ctx, jid.ToNonAD())
	case types.DefaultUserServer:
		other, _ = client.Store.LIDs.GetLIDForPN(ctx, jid.ToNonAD())
	}
	return other
}

// contactName returns the address book name, or else the name the person chose on WhatsApp.
func contactName(client *bridgeClient, jid types.JID) string {
	c, err := client.Store.Contacts.GetContact(context.Background(), jid)
	if err != nil {
		return ""
	}
	if c.FullName != "" {
		return c.FullName
	}
	return c.PushName
}

func chatName(client *bridgeClient, jid types.JID, historyName string) string {
	var existing string
	if client.Messages.db.QueryRow("SELECT name FROM chats WHERE jid = ?", jid.String()).Scan(&existing) == nil && !whatsapp.IsFallbackName(existing, jid) {
		return existing
	}

	if jid.Server != types.GroupServer {
		// Only the address book name, not the push name: a stored push name is not a fallback, so it would
		// stay even after the person is saved as a contact.
		contact, err := client.Store.Contacts.GetContact(context.Background(), jid)
		if err == nil && contact.FullName != "" {
			return contact.FullName
		}
		return jid.User
	}

	name := historyName
	// One network lookup per group per run: a group that kept the fallback name does not repeat
	// the lookup on every message, and events.GroupInfo delivers renames.
	if _, tried := client.groupInfoTried.LoadOrStore(jid.String(), true); name == "" && !tried {
		if info, err := client.GetGroupInfo(context.Background(), jid); err == nil {
			name = info.Name
		}
	}
	if name == "" {
		name = fmt.Sprintf("Group %s", jid.User)
	}
	return name
}

func renameGroup(messageStore *MessageStore, evt *events.GroupInfo) {
	if evt.Name == nil {
		return
	}
	if _, err := messageStore.db.Exec("UPDATE chats SET name = ? WHERE jid = ?", evt.Name.Name, evt.JID.String()); err != nil {
		appLog.Warnf("Failed to update group name: %v", err)
	}
}

func checkNumbers(ctx context.Context, client *bridgeClient, req bridgeapi.CheckNumbersRequest) (string, error) {
	return whatsapp.CheckNumbers(ctx, client, req.Phones)
}
