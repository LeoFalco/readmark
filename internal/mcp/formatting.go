// Package mcp serves the WhatsApp tools to MCP clients. The upstream tools are still behind the
// "upstream" build tag while they are ported to the tenant store.
//
// This file: text the tools return for messages: date, chat, sender and content.
package mcp

import (
	"fmt"
	"strings"
)

func formatMessage(m Message) string {
	out := fmt.Sprintf("[%s] ", m.Timestamp.Format("2006-01-02 15:04:05"))
	if m.ChatName != "" {
		out += fmt.Sprintf("Chat: %s ", m.ChatName)
	}
	contentPrefix := ""
	if m.MediaType != nil && *m.MediaType != "" {
		contentPrefix = fmt.Sprintf("[%s - Message ID: %s - Chat JID: %s] ", *m.MediaType, m.ID, m.ChatJID)
	}
	sender := m.Sender
	switch {
	case m.IsFromMe:
		sender = "Me"
	case m.SenderName != nil && *m.SenderName != "":
		sender = *m.SenderName
	}
	status := ""
	if m.Deleted {
		status = "[deleted] "
	} else if m.Edited {
		status = "[edited] "
	}
	return out + fmt.Sprintf("From: %s: %s%s%s\n", sender, status, contentPrefix, m.Content)
}

func formatMessagesList(messages []Message) string {
	if len(messages) == 0 {
		return "No messages to display."
	}
	var b strings.Builder
	for _, m := range messages {
		b.WriteString(formatMessage(m))
	}
	return b.String()
}
