// Structures the read tools return. Field order is the JSON key order clients see.

package tools

import (
	"strings"
	"time"
)

// IsoTime marshals as ISO-8601 with a numeric offset (never "Z"), the form the tools have always returned.
type IsoTime struct{ time.Time }

func (t IsoTime) String() string {
	layout := "2006-01-02T15:04:05-07:00"
	if t.Nanosecond() != 0 {
		layout = "2006-01-02T15:04:05.000000-07:00"
	}
	return t.Format(layout)
}

func (t IsoTime) MarshalJSON() ([]byte, error) {
	return []byte(`"` + t.String() + `"`), nil
}

type Message struct {
	Timestamp  IsoTime `json:"timestamp"`
	Sender     string  `json:"sender"`
	Content    string  `json:"content"`
	IsFromMe   bool    `json:"is_from_me"`
	ChatJID    string  `json:"chat_jid"`
	ID         string  `json:"id"`
	ChatName   string  `json:"chat_name"`
	MediaType  *string `json:"media_type"`
	Edited     bool    `json:"edited"`
	Deleted    bool    `json:"deleted"`
	SenderName *string `json:"sender_name"`
}

type Chat struct {
	JID             string   `json:"jid"`
	Name            string   `json:"name"`
	LastMessageTime *IsoTime `json:"last_message_time"`
	LastMessage     *string  `json:"last_message"`
	LastSender      *string  `json:"last_sender"`
	LastIsFromMe    *bool    `json:"last_is_from_me"`
}

type Contact struct {
	PhoneNumber string  `json:"phone_number"`
	Name        *string `json:"name"`
	JID         string  `json:"jid"`
}

func PhoneOf(jid string) string {
	user, _, _ := strings.Cut(jid, "@")
	return user
}

type MessageContext struct {
	Message Message   `json:"message"`
	Before  []Message `json:"before"`
	After   []Message `json:"after"`
}

type UnreadChat struct {
	JID             string `json:"jid"`
	Name            string `json:"name"`
	UnreadCount     int    `json:"unread_count"`
	LastMessageTime string `json:"last_message_time"`
}

type WaitResult struct {
	Messages []Message `json:"messages"`
	Cursor   string    `json:"cursor"`
	TimedOut bool      `json:"timed_out"`
}
