// Package whatsapp has the WhatsApp protocol helpers and actions that do not depend on where messages
// are stored or on how the client connects. The bridge and the MCP server of this repository use it, and so
// do other programs, which bring their own client: keep it free of SQLite and of process-wide state.
package whatsapp

import (
	"errors"
	"strings"

	"go.mau.fi/whatsmeow/types"
)

func ToJID(recipient string) (types.JID, error) {
	if strings.Contains(recipient, "@") {
		return types.ParseJID(recipient)
	}
	if recipient == "" || !IsDigits(recipient) {
		return types.JID{}, errors.New("use a phone number with the country code (digits only) or a JID")
	}
	return types.JID{User: recipient, Server: types.DefaultUserServer}, nil
}

func ParseChatJID(s string) (types.JID, error) {
	jid, err := types.ParseJID(s)
	if err == nil && jid.User == "" {
		err = errors.New("missing user")
	}
	return jid, err
}

func ParseGroupJID(s string) (types.JID, error) {
	jid, err := ParseChatJID(s)
	if err == nil && jid.Server != types.GroupServer {
		err = errors.New("not a group JID")
	}
	return jid, err
}
