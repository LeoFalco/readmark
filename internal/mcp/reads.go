package mcp

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LeoFalco/hub/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// names resolves the display names of JIDs for one call, from the tenant's chats and address book.
// An @lid is resolved through its phone number, which the tenant's session knows.
type names struct {
	t     *tools
	c     call
	cache map[string]store.Names
}

func (t *tools) names(c call) *names {
	return &names{t: t, c: c, cache: map[string]store.Names{}}
}

func (n *names) lookup(jid string) store.Names {
	if v, ok := n.cache[jid]; ok {
		return v
	}
	found, err := n.t.Store.LookupNames(n.c.ctx, n.c.tenant, []string{jid})
	if err != nil {
		n.t.Log.Warn("look up names", "tenant", n.c.tenant, "err", err)
	}
	n.cache[jid] = found[jid]
	return found[jid]
}

// counterparts is the other JID of the same person: the phone JID of an @lid, and the reverse.
func (n *names) counterparts(jid string) []string {
	if n.t.Bridge == nil {
		return nil
	}
	return n.t.Bridge.Counterparts(n.c.ctx, n.c.tenant, jid)
}

// contactName is the address book name of a person JID, resolving an @lid through the phone number.
func (n *names) contactName(jid string) string {
	if strings.HasSuffix(jid, "@lid") {
		phones := n.counterparts(jid)
		if len(phones) == 0 {
			return ""
		}
		jid = phones[0]
	} else if !strings.HasSuffix(jid, "@s.whatsapp.net") {
		return ""
	}
	return n.lookup(jid).Contact
}

// senderName is the name of a message sender, which the store keeps without the "@..." (number
// or LID).
func (n *names) senderName(sender string) string {
	candidates := []string{sender + "@lid", sender + "@s.whatsapp.net"}
	for _, jid := range candidates {
		if name := n.contactName(jid); name != "" {
			return name
		}
	}
	for _, jid := range []string{sender + "@s.whatsapp.net", sender + "@lid"} {
		if name := n.lookup(jid).Chat; name != "" {
			return name
		}
	}
	return sender
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// chatName is the stored chat name, unless only the number was known; then the address book name
// or the JID.
func (n *names) chatName(jid, stored string) string {
	if stored != "" && !isDigits(stored) {
		return stored
	}
	if name := n.contactName(jid); name != "" {
		return name
	}
	if stored != "" {
		return stored
	}
	return jid
}

func (n *names) message(m store.Message) Message {
	out := Message{
		Timestamp: isoTime{m.Timestamp.Local()}, Sender: m.Sender, Content: m.Content, IsFromMe: m.IsFromMe,
		ChatJID: m.ChatJID, ID: m.ID, ChatName: n.chatName(m.ChatJID, n.lookup(m.ChatJID).Chat),
		Edited: m.EditedAt != nil, Deleted: m.DeletedAt != nil,
	}
	if m.MediaType != "" {
		mt := m.MediaType
		out.MediaType = &mt
	}
	if !m.IsFromMe {
		name := n.senderName(m.Sender)
		out.SenderName = &name
	}
	return out
}

func (n *names) messages(msgs []store.Message) []Message {
	out := make([]Message, len(msgs))
	for i, m := range msgs {
		out[i] = n.message(m)
	}
	return out
}

func (n *names) chat(c store.ChatSummary, includeLast bool) Chat {
	out := Chat{JID: c.JID, Name: n.chatName(c.JID, c.Name)}
	if !c.LastMessageTime.IsZero() {
		out.LastMessageTime = &isoTime{c.LastMessageTime.Local()}
	}
	if includeLast && c.Last != nil {
		content, sender, fromMe := c.Last.Content, c.Last.Sender, c.Last.IsFromMe
		out.LastMessage, out.LastSender, out.LastIsFromMe = &content, &sender, &fromMe
	}
	return out
}

func (n *names) chats(list []store.ChatSummary, includeLast bool) []Chat {
	out := make([]Chat, len(list))
	for i, c := range list {
		out[i] = n.chat(c, includeLast)
	}
	return out
}

// isoLayouts are the ISO-8601 forms accepted for the date filters; without an offset the time is
// local.
var isoLayouts = []string{
	"2006-01-02T15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04Z07:00", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02",
}

func parseTimeParam(name, value string) (time.Time, error) {
	for _, layout := range isoLayouts {
		if t, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid date format for '%s': %s (use ISO-8601)", name, value)
}

type (
	queryArgs struct {
		Query string `json:"query"`
	}
	jidArgs struct {
		JID string `json:"jid"`
	}
	limitArgs struct {
		Limit int `json:"limit,omitempty"`
	}
	getChatArgs struct {
		ChatJID            string `json:"chat_jid"`
		IncludeLastMessage bool   `json:"include_last_message,omitempty"`
	}
	phoneArgs struct {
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

func (t *tools) addReadTools(s *mcp.Server) {
	pagination := map[string]any{"limit": 20, "page": 0}
	read := func(name, description string) def { return def{s, ScopeRead, name, description} }

	addTool(read("search_contacts", `Search WhatsApp contacts by name or phone number.

Args:
    query: Search term to match against contact names or phone numbers`), t.searchContacts)
	addTool(read("list_messages", `Get WhatsApp messages matching specified criteria with optional context.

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
    context_after: Number of messages to include after each match (default 1)`), t.listMessages,
		defaults(map[string]any{"limit": 20, "page": 0, "include_context": true, "context_before": 1, "context_after": 1}))
	addTool(read("list_chats", `Get WhatsApp chats matching specified criteria.

Args:
    query: Optional search term to filter chats by name or JID
    limit: Maximum number of chats to return (default 20)
    page: Page number for pagination (default 0)
    include_last_message: Whether to include the last message in each chat (default True)
    sort_by: Field to sort results by, either "last_active" or "name" (default "last_active")`), t.listChats,
		defaults(pagination), defaults(map[string]any{"include_last_message": true, "sort_by": "last_active"}),
		enum("sort_by", "last_active", "name"))
	addTool(read("get_chat", `Get WhatsApp chat metadata by JID.

Args:
    chat_jid: The JID of the chat to retrieve
    include_last_message: Whether to include the last message (default True)`), t.getChat,
		defaults(map[string]any{"include_last_message": true}))
	addTool(read("get_direct_chat_by_contact", `Get WhatsApp chat metadata by sender phone number.

Args:
    sender_phone_number: The phone number to search for`), t.getDirectChatByContact)
	addTool(read("get_contact_chats", `Get all WhatsApp chats involving the contact.

Args:
    jid: The contact's JID to search for
    limit: Maximum number of chats to return (default 20)
    page: Page number for pagination (default 0)`), t.getContactChats, defaults(pagination))
	addTool(read("get_last_interaction", `Get most recent WhatsApp message involving the contact.

Args:
    jid: The JID of the contact to search for`), t.getLastInteraction)
	addTool(read("get_message_context", `Get context around a specific WhatsApp message.

Args:
    message_id: The ID of the message to get context for
    before: Number of messages to include before the target message (default 5)
    after: Number of messages to include after the target message (default 5)
    chat_jid: Optional chat JID of the message, needed when the same ID exists in more than one chat`),
		func(c call, a GetMessageContextArgs) (any, error) {
			mc, err := t.getMessageContext(c, t.names(c), a)
			if err != nil {
				return nil, err
			}
			return mc, nil
		},
		defaults(map[string]any{"before": 5, "after": 5}))
	addTool(read("list_unread_chats", `List chats with unread incoming messages, most recent first.

A chat counts as read up to the owner's last read receipt (reading on the phone)
or the owner's last sent message in it, whichever is later.

Args:
    limit: Maximum number of chats to return (default 20)`), t.listUnreadChats, defaults(map[string]any{"limit": 20}))
	addTool(read("wait_for_messages", `Block this session until an incoming message arrives or the time runs out.
Call it again with the returned `+"`cursor`"+` to keep waiting. When a message arrives, draft
the reply and show it to the user, without sending it.

Args:
    chat_jids: Only wait for messages from these chats; all chats when omitted
    timeout_seconds: How long to wait before returning with timed_out true (default 50)
    cursor: The cursor returned by the previous call; omit on the first call

Returns:
    A dictionary with the new incoming messages, the cursor to resume from, and timed_out`), t.waitForMessages,
		defaults(map[string]any{"timeout_seconds": 50}))
}

func phoneOf(jid string) string {
	user, _, _ := strings.Cut(jid, "@")
	return user
}

func (t *tools) searchContacts(c call, a queryArgs) (any, error) {
	chats, err := t.Store.ListChats(c.ctx, c.tenant, store.ChatFilter{Query: a.Query, ExcludeGroups: true, ByName: true, Limit: 50})
	if err != nil {
		return nil, err
	}
	result := []Contact{}
	for _, ch := range chats {
		contact := Contact{PhoneNumber: phoneOf(ch.JID), JID: ch.JID}
		if ch.Name != "" {
			name := ch.Name
			contact.Name = &name
		}
		result = append(result, contact)
	}
	// A chat stored under its @lid has no name in chats: also search the synced address book.
	book, err := t.Store.SearchContacts(c.ctx, c.tenant, a.Query, 50)
	if err != nil {
		return nil, err
	}
	n := t.names(c)
	for _, b := range book {
		if !strings.HasSuffix(b.JID, "@s.whatsapp.net") {
			continue
		}
		contact := Contact{PhoneNumber: phoneOf(b.JID), JID: b.JID}
		for _, name := range []string{b.FullName, b.PushName, b.BusinessName} {
			if name != "" {
				contact.Name = &name
				break
			}
		}
		for _, other := range n.counterparts(b.JID) {
			if strings.HasSuffix(other, "@lid") {
				contact.JID = other
			}
		}
		if !slices.ContainsFunc(result, func(r Contact) bool { return r.JID == contact.JID }) {
			result = append(result, contact)
		}
	}
	return result, nil
}

func (t *tools) listMessages(c call, a ListMessagesArgs) (any, error) {
	f := store.MessageFilter{Sender: a.SenderPhoneNumber, ChatJID: a.ChatJID, Query: a.Query, Limit: a.Limit, Offset: a.Page * a.Limit}
	var err error
	if a.After != "" {
		if f.After, err = parseTimeParam("after", a.After); err != nil {
			return nil, err
		}
	}
	if a.Before != "" {
		if f.Before, err = parseTimeParam("before", a.Before); err != nil {
			return nil, err
		}
	}
	if a.Limit <= 0 {
		return formatMessagesList(nil), nil
	}
	rows, err := t.Store.ListMessages(c.ctx, c.tenant, f)
	if err != nil {
		return nil, err
	}
	n := t.names(c)
	if !a.IncludeContext {
		return formatMessagesList(n.messages(rows)), nil
	}
	result := []Message{}
	for _, r := range rows {
		ctx, err := t.getMessageContext(c, n, GetMessageContextArgs{MessageID: r.ID, Before: a.ContextBefore, After: a.ContextAfter, ChatJID: r.ChatJID})
		if err != nil {
			return nil, err
		}
		result = append(append(append(result, ctx.Before...), ctx.Message), ctx.After...)
	}
	return formatMessagesList(result), nil
}

func (t *tools) getMessageContext(c call, n *names, a GetMessageContextArgs) (MessageContext, error) {
	target, err := t.Store.FindMessage(c.ctx, c.tenant, a.MessageID, a.ChatJID)
	if errors.Is(err, store.ErrNotFound) {
		return MessageContext{}, fmt.Errorf("message with ID %s not found", a.MessageID)
	}
	if err != nil {
		return MessageContext{}, err
	}
	around := func(count int, f store.MessageFilter) ([]Message, error) {
		if count <= 0 {
			return []Message{}, nil
		}
		f.ChatJID, f.Limit = target.ChatJID, count
		rows, err := t.Store.ListMessages(c.ctx, c.tenant, f)
		return n.messages(rows), err
	}
	before, err := around(a.Before, store.MessageFilter{Before: target.Timestamp})
	if err != nil {
		return MessageContext{}, err
	}
	after, err := around(a.After, store.MessageFilter{After: target.Timestamp, Ascending: true})
	if err != nil {
		return MessageContext{}, err
	}
	return MessageContext{Message: n.message(target), Before: before, After: after}, nil
}

func (t *tools) listChats(c call, a ListChatsArgs) (any, error) {
	if a.Limit <= 0 {
		return []Chat{}, nil
	}
	list, err := t.Store.ListChatSummaries(c.ctx, c.tenant, store.ChatFilter{
		Query: a.Query, Limit: a.Limit, Offset: a.Page * a.Limit, ByName: a.SortBy != "last_active"})
	if err != nil {
		return nil, err
	}
	return t.names(c).chats(list, a.IncludeLastMessage), nil
}

func (t *tools) getChat(c call, a getChatArgs) (any, error) {
	chat, err := t.Store.GetChat(c.ctx, c.tenant, a.ChatJID)
	if errors.Is(err, store.ErrNotFound) {
		return (*Chat)(nil), nil
	}
	if err != nil {
		return nil, err
	}
	out := t.names(c).chat(chat, a.IncludeLastMessage)
	return &out, nil
}

func (t *tools) getDirectChatByContact(c call, a phoneArgs) (any, error) {
	list, err := t.Store.ListChatSummaries(c.ctx, c.tenant, store.ChatFilter{JIDContains: a.SenderPhoneNumber, ExcludeGroups: true, Limit: 1})
	if err != nil || len(list) == 0 {
		return (*Chat)(nil), err
	}
	out := t.names(c).chat(list[0], true)
	return &out, nil
}

func (t *tools) getContactChats(c call, a GetContactChatsArgs) (any, error) {
	if a.Limit <= 0 {
		return []Chat{}, nil
	}
	list, err := t.Store.ListChatSummaries(c.ctx, c.tenant, store.ChatFilter{Participant: a.JID, Limit: a.Limit, Offset: a.Page * a.Limit})
	if err != nil {
		return nil, err
	}
	return t.names(c).chats(list, true), nil
}

func (t *tools) getLastInteraction(c call, a jidArgs) (any, error) {
	rows, err := t.Store.ListMessages(c.ctx, c.tenant, store.MessageFilter{Involving: a.JID, Limit: 1})
	if err != nil || len(rows) == 0 {
		return (*string)(nil), err
	}
	text := formatMessage(t.names(c).message(rows[0]))
	return &text, nil
}

// unreadTimeLayout is how list_unread_chats has always shown the time.
const unreadTimeLayout = "2006-01-02 15:04:05-07:00"

func (t *tools) listUnreadChats(c call, a limitArgs) (any, error) {
	list, err := t.Store.UnreadChats(c.ctx, c.tenant, a.Limit)
	if err != nil {
		return nil, err
	}
	n := t.names(c)
	out := make([]UnreadChat, len(list))
	for i, u := range list {
		out[i] = UnreadChat{JID: u.JID, Name: n.chatName(u.JID, u.Name), UnreadCount: u.UnreadCount,
			LastMessageTime: u.LastMessage.Local().Format(unreadTimeLayout)}
	}
	return out, nil
}

// cursorTimeLayout writes the time part of a wait_for_messages cursor; parsing also accepts it
// without the fraction.
const cursorTimeLayout = "2006-01-02 15:04:05.999999999-07:00"

// cursor is "<seq>|<since>": the last message returned and the oldest timestamp still accepted.
type cursor struct {
	seq   int64
	since time.Time
	raw   string // the since part as given, kept as is in the next cursor
}

func parseCursor(s string) (cursor, error) {
	seqText, since, ok := strings.Cut(s, "|")
	seq, err := strconv.ParseInt(strings.TrimSpace(seqText), 10, 64)
	if !ok || err != nil {
		return cursor{}, fmt.Errorf("invalid cursor: %s", s)
	}
	at, err := time.Parse("2006-01-02 15:04:05.999999999Z07:00", since)
	if err != nil {
		return cursor{}, fmt.Errorf("invalid cursor: %s", s)
	}
	return cursor{seq: seq, since: at, raw: since}, nil
}

func (c cursor) String() string { return fmt.Sprintf("%d|%s", c.seq, c.raw) }

// startCursor skips everything already stored, but accepts messages up to 10 minutes old, so one
// delivered just after the cursor is made is not lost.
func (t *tools) startCursor(c call) (cursor, error) {
	seq, err := t.Store.MaxSeq(c.ctx, c.tenant)
	since := time.Now().Add(-10 * time.Minute).Local().Format(cursorTimeLayout)
	at, _ := time.Parse(cursorTimeLayout, since)
	return cursor{seq: seq, since: at, raw: since}, err
}

// expandJIDs returns each person JID with its counterpart (phone JID and @lid); groups pass as
// they are.
func (n *names) expandJIDs(jids []string) []string {
	result := []string{}
	for _, jid := range jids {
		for _, candidate := range append([]string{jid}, n.counterparts(jid)...) {
			if !slices.Contains(result, candidate) {
				result = append(result, candidate)
			}
		}
	}
	return result
}

// waitForMessages polls the store until incoming messages arrive or the timeout passes; the
// returned cursor resumes from there.
func (t *tools) waitForMessages(c call, a WaitForMessagesArgs) (any, error) {
	var cur cursor
	var err error
	if a.Cursor == "" {
		cur, err = t.startCursor(c)
	} else {
		cur, err = parseCursor(a.Cursor)
	}
	if err != nil {
		return nil, err
	}
	n := t.names(c)
	var chats []string
	if len(a.ChatJIDs) > 0 {
		chats = n.expandJIDs(a.ChatJIDs)
	}
	release, ok := t.startWait(c.tenant)
	if !ok {
		return nil, fmt.Errorf("at most %d wait_for_messages calls may run at once for this account; wait for one to return",
			t.MaxWaitsPerTenant)
	}
	defer release()
	// Each check is its own short transaction: no database connection is held while sleeping.
	timeout := min(time.Duration(a.TimeoutSeconds*float64(time.Second)), t.MaxWait)
	deadline := time.Now().Add(timeout)
	for {
		found, err := t.Store.NewIncoming(c.ctx, c.tenant, cur.seq, cur.since, chats)
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			cur.seq = found[len(found)-1].Seq
		}
		if len(found) > 0 || !time.Now().Before(deadline) {
			return WaitResult{Messages: n.messages(found), Cursor: cur.String(), TimedOut: len(found) == 0}, nil
		}
		select {
		case <-c.ctx.Done():
			return nil, c.ctx.Err()
		case <-time.After(t.PollInterval):
		}
	}
}
