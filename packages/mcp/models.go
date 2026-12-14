// Structures returned by the SQLite reads. Field order is the JSON key order clients see.
package main

import "time"

// isoTime marshals as ISO-8601 with a numeric offset (never "Z"), the form the tools have always returned.
type isoTime struct{ time.Time }

func (t isoTime) String() string {
	layout := "2006-01-02T15:04:05-07:00"
	if t.Nanosecond() != 0 {
		layout = "2006-01-02T15:04:05.000000-07:00"
	}
	return t.Format(layout)
}

func (t isoTime) MarshalJSON() ([]byte, error) {
	return []byte(`"` + t.String() + `"`), nil
}

type Message struct {
	Timestamp  isoTime `json:"timestamp"`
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
	LastMessageTime *isoTime `json:"last_message_time"`
	LastMessage     *string  `json:"last_message"`
	LastSender      *string  `json:"last_sender"`
	LastIsFromMe    *bool    `json:"last_is_from_me"`
}

type Contact struct {
	PhoneNumber string  `json:"phone_number"`
	Name        *string `json:"name"`
	JID         string  `json:"jid"`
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

// Result is the answer of the tools that act through the bridge.
type Result struct {
	Success bool    `json:"success"`
	Message string  `json:"message,omitempty"`
	Text    *string `json:"text,omitempty"`
	// Set by download_media and transcribe_audio.
	FilePath string `json:"file_path,omitempty"`
}

type WaitResult struct {
	Messages []Message `json:"messages"`
	Cursor   string    `json:"cursor"`
	TimedOut bool      `json:"timed_out"`
}

type WatchResult struct {
	Success  bool     `json:"success"`
	Message  string   `json:"message,omitempty"`
	Watching []string `json:"watching,omitempty"`
	Note     string   `json:"note,omitempty"`
}
