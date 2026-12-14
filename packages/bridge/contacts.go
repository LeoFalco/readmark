package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

// toJID accepts a full JID or only a phone number.
func toJID(recipient string) (types.JID, error) {
	if strings.Contains(recipient, "@") {
		return types.ParseJID(recipient)
	}
	return types.JID{User: recipient, Server: types.DefaultUserServer}, nil
}

// parseJIDParam validates a JID from a request: a group JID when group is true, otherwise a person's JID.
func parseJIDParam(s string, group bool) (types.JID, error) {
	jid, err := types.ParseJID(s)
	switch {
	case err != nil:
		return jid, err
	case group && jid.Server != types.GroupServer:
		return jid, errors.New("not a group JID")
	case jid.User == "":
		return jid, errors.New("missing user")
	}
	return jid, nil
}

// senderJID returns the full JID of a sender from messages.db, which stores only the user part.
// The server (@lid or phone number) comes from the session's LID map.
func senderJID(client *bridgeClient, sender string, isFromMe bool) types.JID {
	if isFromMe {
		// After a logout the ID is nil. The send that follows fails with an error instead of a panic here.
		if id := client.Store.ID; id != nil {
			return id.ToNonAD()
		}
		return types.EmptyJID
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

// groupInfoTried marks the groups whose name was already requested from the network in this run.
var groupInfoTried sync.Map

// isFallbackName tells a name the bridge made up from a real one, so a real name replaces it when one
// appears: "Group <id>" for a group, a number (the chat's or the sender's) for a person.
func isFallbackName(name string, jid types.JID) bool {
	if jid.Server == types.GroupServer {
		return name == "" || name == "Group "+jid.User
	}
	return strings.Trim(name, "0123456789") == ""
}

// chatName picks the chat name: the stored one, the group name a history sync carries (historyName),
// the group name from the network, or the contact name, with the number as the last resort.
func chatName(client *bridgeClient, messageStore *MessageStore, jid types.JID, historyName string) string {
	var existing string
	if messageStore.db.QueryRow("SELECT name FROM chats WHERE jid = ?", jid.String()).Scan(&existing) == nil && !isFallbackName(existing, jid) {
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
	if _, tried := groupInfoTried.LoadOrStore(jid.String(), true); name == "" && !tried {
		if info, err := client.GetGroupInfo(context.Background(), jid); err == nil {
			name = info.Name
		}
	}
	if name == "" {
		name = fmt.Sprintf("Group %s", jid.User)
	}
	return name
}

// renameGroup stores a group's new name when WhatsApp reports a rename.
func renameGroup(messageStore *MessageStore, evt *events.GroupInfo) {
	if evt.Name == nil {
		return
	}
	if _, err := messageStore.db.Exec("UPDATE chats SET name = ? WHERE jid = ?", evt.Name.Name, evt.JID.String()); err != nil {
		appLog.Warnf("Failed to update group name: %v", err)
	}
}

// phoneFormatting strips what people type around the digits of a phone number.
var phoneFormatting = strings.NewReplacer("+", "", " ", "", "-", "", "(", "", ")", "")

type checkNumbersRequest struct {
	Phones []string `json:"phones"`
}

// checkNumbers reports, one line per number, whether it is on WhatsApp and the JID WhatsApp resolved
// for it, which can differ from the number typed (for example a Brazilian mobile with or without the ninth digit).
func checkNumbers(ctx context.Context, client *bridgeClient, req checkNumbersRequest) (string, error) {
	queries := make([]string, len(req.Phones))
	for i, phone := range req.Phones {
		digits := phoneFormatting.Replace(phone)
		if digits == "" || strings.Trim(digits, "0123456789") != "" {
			return "", fmt.Errorf("invalid phone number %q: use digits with the country code", phone)
		}
		queries[i] = "+" + digits
	}
	resp, err := client.IsOnWhatsApp(ctx, queries)
	if err != nil {
		return "", fmt.Errorf("error checking numbers: %w", err)
	}
	byQuery := make(map[string]types.IsOnWhatsAppResponse, len(resp))
	for _, info := range resp {
		byQuery[strings.TrimPrefix(info.Query, "+")] = info
	}
	lines := make([]string, len(queries))
	for i, q := range queries {
		number := q[1:]
		info, ok := byQuery[number]
		if !ok || !info.IsIn {
			lines[i] = number + ": not on WhatsApp"
			continue
		}
		// With LID addressing the JID is the LID, and the phone number JID comes separately.
		jid := info.PhoneNumber
		if jid.IsEmpty() {
			jid = info.JID
		}
		lines[i] = fmt.Sprintf("%s: on WhatsApp as %s", number, jid)
		if v := info.VerifiedName; v != nil && v.Details.GetVerifiedName() != "" {
			lines[i] += fmt.Sprintf(", business %q (verified level: %s)", v.Details.GetVerifiedName(), v.VerifiedLevel)
		}
	}
	return strings.Join(lines, "\n"), nil
}
