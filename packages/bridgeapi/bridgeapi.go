// Package bridgeapi is the contract between the bridge and the MCP server: where the bridge listens,
// the files it keeps, the body of each POST route and the limits both sides state. The bridge serves
// it and the MCP server calls it, so a change here reaches both.
//
// The request types are also the input of the MCP tools: a field without omitempty is a required
// tool argument.
package bridgeapi

import "time"

const (
	Port = "8080"
	Addr = "127.0.0.1:" + Port

	// Paths inside the bridge's folder, which the bridge must be started from.
	StoreDir   = "store"
	MessagesDB = StoreDir + "/messages.db"
	// The whatsmeow session: keys, contacts and the LID map.
	SessionDB = StoreDir + "/whatsapp.db"
	TokenFile = StoreDir + "/api_token"

	// ReadyLog is what the bridge logs once the routes answer.
	ReadyLog = "REST server is running"
)

const (
	// RequestDeadline bounds every request in the bridge. A caller that waits longer always gets the answer.
	RequestDeadline = 3 * time.Minute
)

// Result is the answer of every POST route.
type Result struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

// Route is the name of a POST route, tied to the body it takes.
type Route[Req any] string

func (r Route[Req]) Path() string { return "/api/" + string(r) }

const (
	Send             Route[SendRequest]             = "send"
	SendFile         Route[SendFileRequest]         = "send_file"
	Forward          Route[ForwardRequest]          = "forward"
	Download         Route[MessageRef]              = "download"
	React            Route[ReactRequest]            = "react"
	Edit             Route[EditRequest]             = "edit"
	Delete           Route[MessageRef]              = "delete"
	MarkRead         Route[ChatRequest]             = "mark_read"
	Typing           Route[TypingRequest]           = "typing"
	LastSeen         Route[LastSeenRequest]         = "last_seen"
	GroupCreate      Route[GroupCreateRequest]      = "group_create"
	GroupAdd         Route[GroupAddRequest]         = "group_add"
	GroupInfo        Route[GroupRequest]            = "group_info"
	GroupLeave       Route[GroupRequest]            = "group_leave"
	GroupInvite      Route[GroupInviteRequest]      = "group_invite"
	GroupPhoto       Route[GroupPhotoRequest]       = "group_photo"
	GroupDescription Route[GroupDescriptionRequest] = "group_description"
	Poll             Route[PollRequest]             = "poll"
	PollVotes        Route[PollVotesRequest]        = "poll_votes"
	RequestHistory   Route[HistoryRequest]          = "request_history"
	CheckNumbers     Route[CheckNumbersRequest]     = "check_numbers"
)

type SendRequest struct {
	Recipient string `json:"recipient"`
	Message   string `json:"message"`
	// ID of a message stored in messages.db, to reply with a quote.
	ReplyTo string `json:"reply_to,omitempty"`
	// Phone numbers or JIDs to mention. The text must contain "@<number>" for the mention to show.
	Mentions []string `json:"mentions,omitempty"`
}

type SendFileRequest struct {
	Recipient string `json:"recipient"`
	MediaPath string `json:"media_path"`
}

type MessageRef struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
}

type ForwardRequest struct {
	ChatJID   string `json:"chat_jid"`
	MessageID string `json:"message_id"`
	Recipient string `json:"recipient"`
}

type ReactRequest struct {
	ChatJID   string `json:"chat_jid"`
	MessageID string `json:"message_id"`
	// An empty emoji removes the reaction.
	Emoji string `json:"emoji"`
}

type EditRequest struct {
	ChatJID   string `json:"chat_jid"`
	MessageID string `json:"message_id"`
	Message   string `json:"message"`
}

type ChatRequest struct {
	ChatJID string `json:"chat_jid"`
}

type TypingRequest struct {
	ChatJID string `json:"chat_jid"`
	// One of TypingStates.
	State string `json:"state,omitempty"`
}

type LastSeenRequest struct {
	Recipient string `json:"recipient"`
}

type GroupRequest struct {
	GroupJID string `json:"group_jid"`
}

type GroupCreateRequest struct {
	Name         string   `json:"name"`
	Participants []string `json:"participants"`
}

type GroupAddRequest struct {
	GroupJID     string   `json:"group_jid"`
	Participants []string `json:"participants"`
}

type GroupInviteRequest struct {
	GroupJID string `json:"group_jid"`
	Reset    bool   `json:"reset,omitempty"`
}

type GroupDescriptionRequest struct {
	GroupJID    string `json:"group_jid"`
	Description string `json:"description"`
}

type GroupPhotoRequest struct {
	GroupJID    string `json:"group_jid"`
	PhotoBase64 string `json:"photo_base64"`
}

type PollRequest struct {
	ChatJID  string   `json:"chat_jid"`
	Question string   `json:"question"`
	Options  []string `json:"options"`
	// 0 allows several answers, 1 allows only one.
	SelectableCount int `json:"selectable_count,omitempty"`
}

// PollVotesRequest names a poll by its ID, or the latest poll of a chat.
type PollVotesRequest struct {
	ChatJID string `json:"chat_jid,omitempty"`
	PollID  string `json:"poll_id,omitempty"`
}

type HistoryRequest struct {
	ChatJID string `json:"chat_jid"`
	Count   int    `json:"count,omitempty"`
}

type CheckNumbersRequest struct {
	Phones []string `json:"phones"`
}
