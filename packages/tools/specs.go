package tools

import (
	"fmt"
	"time"

	"github.com/LeoFalco/readmark/packages/bridgeapi"
	"github.com/LeoFalco/readmark/packages/whatsapp"
)

type (
	QueryArgs struct {
		Query string `json:"query"`
	}
	JIDArgs struct {
		JID string `json:"jid"`
	}
	LimitArgs struct {
		Limit int `json:"limit,omitempty"`
	}
	GetChatArgs struct {
		ChatJID            string `json:"chat_jid"`
		IncludeLastMessage bool   `json:"include_last_message,omitempty"`
	}
	PhoneArgs struct {
		SenderPhoneNumber string `json:"sender_phone_number"`
	}
)

type ListMessagesArgs struct {
	After             string `json:"after,omitempty"`
	Before            string `json:"before,omitempty"`
	SenderPhoneNumber string `json:"sender_phone_number,omitempty"`
	ChatJID           string `json:"chat_jid,omitempty"`
	Query             string `json:"query,omitempty"`
	Limit             int    `json:"limit,omitempty"`
	Page              int    `json:"page,omitempty"`
	IncludeContext    bool   `json:"include_context,omitempty"`
	ContextBefore     int    `json:"context_before,omitempty"`
	ContextAfter      int    `json:"context_after,omitempty"`
}

type GetMessageContextArgs struct {
	MessageID string `json:"message_id"`
	Before    int    `json:"before,omitempty"`
	After     int    `json:"after,omitempty"`
	ChatJID   string `json:"chat_jid,omitempty"`
}

type ListChatsArgs struct {
	Query              string `json:"query,omitempty"`
	Limit              int    `json:"limit,omitempty"`
	Page               int    `json:"page,omitempty"`
	IncludeLastMessage bool   `json:"include_last_message,omitempty"`
	SortBy             string `json:"sort_by,omitempty"`
}

type GetContactChatsArgs struct {
	JID   string `json:"jid"`
	Limit int    `json:"limit,omitempty"`
	Page  int    `json:"page,omitempty"`
}

type WaitForMessagesArgs struct {
	ChatJIDs       []string `json:"chat_jids,omitempty"`
	TimeoutSeconds float64  `json:"timeout_seconds,omitempty"`
	Cursor         string   `json:"cursor,omitempty"`
}

var isoLayouts = []string{
	"2006-01-02T15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04Z07:00", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02",
}

// ParseTime reads the date filter called name; without an offset the time is local.
func ParseTime(name, value string) (time.Time, error) {
	for _, layout := range isoLayouts {
		if t, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid date format for '%s': %s (use ISO-8601)", name, value)
}

var pagination = Defaults(map[string]any{"limit": 20, "page": 0})

const RecipientArg = `recipient: The recipient - either a phone number with country code but no + or other symbols,
             or a JID (e.g., "123456789@s.whatsapp.net" or a group JID like "123456789@g.us")`

// The tools that read the stored messages.
var (
	SearchContacts = Spec[QueryArgs]{Name: "search_contacts", Description: `Search WhatsApp contacts by name or phone number.

Args:
    query: Search term to match against contact names or phone numbers`}

	ListMessages = Spec[ListMessagesArgs]{Name: "list_messages", Description: `Get WhatsApp messages matching specified criteria with optional context.

Args:
    after: Optional ISO-8601 formatted string to only return messages after this date
    before: Optional ISO-8601 formatted string to only return messages before this date
    sender_phone_number: Optional phone number to filter messages by sender
    chat_jid: Optional chat JID to filter messages by chat
    query: Optional search term to filter messages by content
    limit: Maximum number of messages to return (default 20)
    page: Page number for pagination (default 0)
    include_context: Whether to include messages before and after matches (default True)
    context_before: Number of messages to include before each match (default 1)
    context_after: Number of messages to include after each match (default 1)`,
		Fixes: []SchemaFix{Defaults(map[string]any{"limit": 20, "page": 0, "include_context": true, "context_before": 1, "context_after": 1})}}

	ListChats = Spec[ListChatsArgs]{Name: "list_chats", Description: `Get WhatsApp chats matching specified criteria.

Args:
    query: Optional search term to filter chats by name or JID
    limit: Maximum number of chats to return (default 20)
    page: Page number for pagination (default 0)
    include_last_message: Whether to include the last message in each chat (default True)
    sort_by: Field to sort results by, either "last_active" or "name" (default "last_active")`,
		Fixes: []SchemaFix{pagination, Defaults(map[string]any{"include_last_message": true, "sort_by": "last_active"}),
			Enum("sort_by", "last_active", "name")}}

	GetChat = Spec[GetChatArgs]{Name: "get_chat", Description: `Get WhatsApp chat metadata by JID.

Args:
    chat_jid: The JID of the chat to retrieve
    include_last_message: Whether to include the last message (default True)`,
		Fixes: []SchemaFix{Defaults(map[string]any{"include_last_message": true})}}

	GetDirectChatByContact = Spec[PhoneArgs]{Name: "get_direct_chat_by_contact", Description: `Get WhatsApp chat metadata by sender phone number.

Args:
    sender_phone_number: The phone number to search for`}

	GetContactChats = Spec[GetContactChatsArgs]{Name: "get_contact_chats", Description: `Get all WhatsApp chats involving the contact.

Args:
    jid: The contact's JID to search for
    limit: Maximum number of chats to return (default 20)
    page: Page number for pagination (default 0)`, Fixes: []SchemaFix{pagination}}

	GetLastInteraction = Spec[JIDArgs]{Name: "get_last_interaction", Description: `Get most recent WhatsApp message involving the contact.

Args:
    jid: The JID of the contact to search for`}

	GetMessageContext = Spec[GetMessageContextArgs]{Name: "get_message_context", Description: `Get context around a specific WhatsApp message.

Args:
    message_id: The ID of the message to get context for
    before: Number of messages to include before the target message (default 5)
    after: Number of messages to include after the target message (default 5)
    chat_jid: Optional chat JID of the message, needed when the same ID exists in more than one chat`,
		Fixes: []SchemaFix{Defaults(map[string]any{"before": 5, "after": 5})}}

	ListUnreadChats = Spec[LimitArgs]{Name: "list_unread_chats", Description: `List chats with unread incoming messages, most recent first.

A chat counts as read up to the owner's last read receipt (reading on the phone)
or the owner's last sent message in it, whichever is later.

Args:
    limit: Maximum number of chats to return (default 20)`, Fixes: []SchemaFix{Defaults(map[string]any{"limit": 20})}}
)

// The tools that act on WhatsApp. Their arguments are the requests of the local bridge's routes.
var (
	SendMessage = Spec[bridgeapi.SendRequest]{Name: "send_message", Description: `Send a WhatsApp message to a person or group. For group chats use the JID.

Args:
    ` + RecipientArg + `
    message: The message text to send
    reply_to: Optional message ID (from list_messages) to reply quoting it
    mentions: Optional phone numbers or JIDs to mention; the text must contain "@<number>" for each`}

	MarkChatRead = Spec[bridgeapi.ChatRequest]{Name: "mark_chat_read", Description: `Mark the unread incoming messages of a chat as read. Senders will see the blue ticks.

Args:
    chat_jid: The JID of the chat (from list_unread_chats or list_chats)`}

	SendReaction = Spec[bridgeapi.ReactRequest]{Name: "send_reaction", Description: `React to a message with an emoji. An empty emoji removes the reaction.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (from list_messages)
    emoji: A single emoji, e.g. "👍", or "" to remove`}

	EditMessage = Spec[bridgeapi.EditRequest]{Name: "edit_message", Description: fmt.Sprintf(`Replace the text of a text message you sent, up to %.0f minutes after sending it.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (returned by send_message)
    message: The new text`, whatsapp.EditWindow.Minutes())}

	DeleteMessage = Spec[bridgeapi.MessageRef]{Name: "delete_message", Description: fmt.Sprintf(`Delete a message you sent for everyone in the chat, up to %.0f hours after sending it. It cannot be undone.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (returned by send_message)`, whatsapp.DeleteWindow.Hours())}

	SetTyping = Spec[bridgeapi.TypingRequest]{Name: "set_typing", Description: fmt.Sprintf(`Show "typing…" or "recording audio…" in a chat while working out a reply, or stop it.
WhatsApp hides the indicator by itself after a while, or when a message is sent; call again to keep it.
Always finish with state %q: until then the account shows as online and the phone gets no notifications.

Args:
    chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
    state: %q, %q (audio) or %q to stop`, whatsapp.TypingPaused, whatsapp.TypingText, whatsapp.TypingAudio, whatsapp.TypingPaused),
		Fixes: []SchemaFix{Defaults(map[string]any{"state": whatsapp.TypingText}), Enum("state", whatsapp.TypingStates...)}}

	GetLastSeen = Spec[bridgeapi.LastSeenRequest]{Name: "get_last_seen", Description: `Tell whether a contact is online now and, if not, when they were last seen.
The contact's privacy settings (or yours) may hide the last seen; then the answer says so.
Takes a few seconds, and shows your account as online for that time.

Args:
    recipient: Phone number with country code (no + or symbols) or the contact JID`}

	ForwardMessage = Spec[bridgeapi.ForwardRequest]{Name: "forward_message", Description: `Forward a text, image, video, audio or document message to another chat, shown with WhatsApp's "Forwarded" label.

Args:
    chat_jid: The JID of the chat the message is in
    message_id: The message ID (from list_messages)
    recipient: A phone number with country code but no + or other symbols, or a JID (group JIDs end with @g.us)`}

	GetGroupParticipants = Spec[bridgeapi.GroupRequest]{Name: "get_group_participants", Description: `List the members of a WhatsApp group: count, then one "name (number)" per line.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)`}

	CreateGroup = Spec[bridgeapi.GroupCreateRequest]{Name: "create_group", Description: fmt.Sprintf(`Create a WhatsApp group with you as its admin and add people to it.
WhatsApp may refuse someone whose privacy settings block being added; the group is still created
and the answer names them.

Args:
    name: The group name, 1 to %d characters
    participants: Phone numbers with country code (no + or symbols) or contact JIDs; you are added by yourself`, whatsapp.MaxGroupNameLength)}

	AddGroupParticipants = Spec[bridgeapi.GroupAddRequest]{Name: "add_group_participants", Description: `Add people to a WhatsApp group. Requires being an admin of the group.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)
    participants: Phone numbers with country code (no + or symbols) or contact JIDs`}

	LeaveGroup = Spec[bridgeapi.GroupRequest]{Name: "leave_group", Description: `Leave a WhatsApp group. Only someone in the group, or an invite link, can bring you back, so confirm with the user first.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)`}

	GetGroupInviteLink = Spec[bridgeapi.GroupInviteRequest]{Name: "get_group_invite_link", Description: `Get a WhatsApp group's invite link, to bring in someone whose privacy settings refuse being
added. Requires being an admin of the group.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)
    reset: Revoke the current link and make a new one; whoever has the old link can no longer join (default False)`,
		Fixes: []SchemaFix{Defaults(map[string]any{"reset": false})}}

	SetGroupDescription = Spec[bridgeapi.GroupDescriptionRequest]{Name: "set_group_description", Description: fmt.Sprintf(`Replace a WhatsApp group's description. Requires being an admin of the group, unless it lets
everyone edit its info.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)
    description: The new description, at most %d characters; empty removes it`, whatsapp.MaxGroupDescriptionLength)}

	SetGroupPhoto = Spec[bridgeapi.GroupPhotoRequest]{Name: "set_group_photo", Description: fmt.Sprintf(`Replace a WhatsApp group's photo. Requires being an admin of the group, unless it lets everyone
edit its info.

Args:
    group_jid: The group JID (ends with @g.us, from list_chats)
    photo_base64: A square JPEG (640x640 is what WhatsApp shows), base64 encoded, at most %d bytes; it is not resized`, whatsapp.MaxGroupPhotoBytes)}

	SendPoll = Spec[bridgeapi.PollRequest]{Name: "send_poll", Description: fmt.Sprintf(`Send a native WhatsApp poll to a chat or group.

Args:
    chat_jid: The chat JID (group ends with @g.us) or a phone number with country code
    question: The poll question
    options: %d to %d answer options
    selectable_count: How many options each person may pick; 1 = single choice, 0 = any number`, whatsapp.MinPollOptions, whatsapp.MaxPollOptions),
		Fixes: []SchemaFix{Defaults(map[string]any{"selectable_count": 1})}}

	CheckNumbers = Spec[bridgeapi.CheckNumbersRequest]{Name: "check_whatsapp_numbers", Description: `Check whether phone numbers are on WhatsApp, one line per number.

A registered number comes with the JID WhatsApp resolved for it, which can differ from the number
given (for example a Brazilian mobile with or without the ninth digit); send to that JID. Business
accounts also show their verified name.

Args:
    phones: Phone numbers with the country code, e.g. ["5511999990000"]`}

	RequestChatHistory = Spec[bridgeapi.HistoryRequest]{Name: "request_chat_history", Description: fmt.Sprintf(`Ask the phone for messages older than the oldest one stored for a chat, then read them with list_messages.
The phone must be online. Waits up to %.0f s for the answer and reports how many older messages were stored.
Call again to go further back.

Args:
    chat_jid: The JID of the chat (from list_chats); the chat needs at least one stored message
    count: How many older messages to ask for (default %d)`, whatsapp.HistoryAnswerTimeout.Seconds(), whatsapp.DefaultHistoryCount),
		Fixes: []SchemaFix{Defaults(map[string]any{"count": whatsapp.DefaultHistoryCount})}}
)

// GetPollVotes takes what must have been up for a vote to be known: each server names its own.
func GetPollVotes(connected string) Spec[bridgeapi.PollVotesRequest] {
	return Spec[bridgeapi.PollVotesRequest]{Name: "get_poll_votes", Description: `Show who voted what in a poll sent with send_poll and, in groups, who has not voted yet.
Only votes received while ` + connected + ` are known.

Args:
    chat_jid: The chat JID; uses the latest poll sent there when poll_id is empty
    poll_id: The poll message ID returned by send_poll`,
		Fixes: []SchemaFix{Defaults(map[string]any{"chat_jid": "", "poll_id": ""})}}
}
