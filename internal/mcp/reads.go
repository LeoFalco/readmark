package mcp

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LeoFalco/readmark/internal/oauth"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/LeoFalco/readmark/packages/tools"
	"github.com/LeoFalco/readmark/packages/whatsapp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// names resolves the display names of JIDs for one call, from the tenant's chats and address book.
// An @lid is resolved through its phone number, which the tenant's session knows.
type names struct {
	t     *toolset
	c     call
	cache map[string]store.Names
}

func (t *toolset) names(c call) *names {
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

func (n *names) counterparts(jid string) []string {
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

// chatName is the stored chat name, unless only the number was known; then the address book name
// or the JID.
func (n *names) chatName(jid, stored string) string {
	if stored != "" && !whatsapp.IsDigits(stored) {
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

func (n *names) message(m store.Message) tools.Message {
	out := tools.Message{
		Timestamp: tools.IsoTime{Time: m.Timestamp.Local()}, Sender: m.Sender, Content: m.Content, IsFromMe: m.IsFromMe,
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

func (n *names) messages(msgs []store.Message) []tools.Message {
	out := make([]tools.Message, len(msgs))
	for i, m := range msgs {
		out[i] = n.message(m)
	}
	return out
}

func (n *names) chat(c store.ChatSummary, includeLast bool) tools.Chat {
	out := tools.Chat{JID: c.JID, Name: n.chatName(c.JID, c.Name)}
	if !c.LastMessageTime.IsZero() {
		out.LastMessageTime = &tools.IsoTime{Time: c.LastMessageTime.Local()}
	}
	if includeLast && c.Last != nil {
		content, sender, fromMe := c.Last.Content, c.Last.Sender, c.Last.IsFromMe
		out.LastMessage, out.LastSender, out.LastIsFromMe = &content, &sender, &fromMe
	}
	return out
}

func (n *names) chats(list []store.ChatSummary, includeLast bool) []tools.Chat {
	out := make([]tools.Chat, len(list))
	for i, c := range list {
		out[i] = n.chat(c, includeLast)
	}
	return out
}

func (t *toolset) addReadTools(s *mcp.Server) {
	const read = oauth.ScopeRead
	addTool(s, read, tools.SearchContacts, t.searchContacts)
	addTool(s, read, tools.ListMessages, t.listMessages)
	addTool(s, read, tools.ListChats, t.listChats)
	addTool(s, read, tools.GetChat, t.getChat)
	addTool(s, read, tools.GetDirectChatByContact, t.getDirectChatByContact)
	addTool(s, read, tools.GetContactChats, t.getContactChats)
	addTool(s, read, tools.GetLastInteraction, t.getLastInteraction)
	addTool(s, read, tools.GetMessageContext, func(c call, a tools.GetMessageContextArgs) (any, error) {
		mc, err := t.getMessageContext(c, t.names(c), a)
		if err != nil {
			return nil, err
		}
		return mc, nil
	})
	addTool(s, read, tools.ListUnreadChats, t.listUnreadChats)
	addTool(s, read, tools.Spec[tools.WaitForMessagesArgs]{Name: "wait_for_messages", Description: `Block this session until an incoming message arrives or the time runs out.
Call it again with the returned ` + "`cursor`" + ` to keep waiting. When a message arrives, draft
the reply and show it to the user, without sending it.

Args:
    chat_jids: Only wait for messages from these chats; all chats when omitted
    timeout_seconds: How long to wait before returning with timed_out true (default 50)
    cursor: The cursor returned by the previous call; omit on the first call

Returns:
    A dictionary with the new incoming messages, the cursor to resume from, and timed_out`,
		Fixes: []tools.SchemaFix{tools.Defaults(map[string]any{"timeout_seconds": 50})}}, t.waitForMessages)
}

func (t *toolset) searchContacts(c call, a tools.QueryArgs) (any, error) {
	chats, err := t.Store.ListChatSummaries(c.ctx, c.tenant, store.ChatFilter{Query: a.Query, ExcludeGroups: true, ByName: true, Limit: 50})
	if err != nil {
		return nil, err
	}
	result := []tools.Contact{}
	for _, ch := range chats {
		contact := tools.Contact{PhoneNumber: tools.PhoneOf(ch.JID), JID: ch.JID}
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
		contact := tools.Contact{PhoneNumber: tools.PhoneOf(b.JID), JID: b.JID}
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
		if !slices.ContainsFunc(result, func(r tools.Contact) bool { return r.JID == contact.JID }) {
			result = append(result, contact)
		}
	}
	return result, nil
}

func (t *toolset) listMessages(c call, a tools.ListMessagesArgs) (any, error) {
	f := store.MessageFilter{Sender: a.SenderPhoneNumber, ChatJID: a.ChatJID, Query: a.Query, Limit: a.Limit, Offset: a.Page * a.Limit}
	var err error
	if a.After != "" {
		if f.After, err = tools.ParseTime("after", a.After); err != nil {
			return nil, err
		}
	}
	if a.Before != "" {
		if f.Before, err = tools.ParseTime("before", a.Before); err != nil {
			return nil, err
		}
	}
	if a.Limit <= 0 {
		return tools.FormatMessages(nil), nil
	}
	rows, err := t.Store.ListMessages(c.ctx, c.tenant, f)
	if err != nil {
		return nil, err
	}
	n := t.names(c)
	if !a.IncludeContext {
		return tools.FormatMessages(n.messages(rows)), nil
	}
	result := []tools.Message{}
	for _, r := range rows {
		ctx, err := t.getMessageContext(c, n, tools.GetMessageContextArgs{MessageID: r.ID, Before: a.ContextBefore, After: a.ContextAfter, ChatJID: r.ChatJID})
		if err != nil {
			return nil, err
		}
		result = append(append(append(result, ctx.Before...), ctx.Message), ctx.After...)
	}
	return tools.FormatMessages(result), nil
}

func (t *toolset) getMessageContext(c call, n *names, a tools.GetMessageContextArgs) (tools.MessageContext, error) {
	target, err := t.Store.FindMessage(c.ctx, c.tenant, a.MessageID, a.ChatJID)
	if errors.Is(err, store.ErrNotFound) {
		return tools.MessageContext{}, fmt.Errorf("message with ID %s not found", a.MessageID)
	}
	if err != nil {
		return tools.MessageContext{}, err
	}
	around := func(count int, f store.MessageFilter) ([]tools.Message, error) {
		if count <= 0 {
			return []tools.Message{}, nil
		}
		f.ChatJID, f.Limit = target.ChatJID, count
		rows, err := t.Store.ListMessages(c.ctx, c.tenant, f)
		return n.messages(rows), err
	}
	before, err := around(a.Before, store.MessageFilter{Before: target.Timestamp})
	if err != nil {
		return tools.MessageContext{}, err
	}
	after, err := around(a.After, store.MessageFilter{After: target.Timestamp, Ascending: true})
	if err != nil {
		return tools.MessageContext{}, err
	}
	return tools.MessageContext{Message: n.message(target), Before: before, After: after}, nil
}

func (t *toolset) listChats(c call, a tools.ListChatsArgs) (any, error) {
	if a.Limit <= 0 {
		return []tools.Chat{}, nil
	}
	list, err := t.Store.ListChatSummaries(c.ctx, c.tenant, store.ChatFilter{
		Query: a.Query, Limit: a.Limit, Offset: a.Page * a.Limit, ByName: a.SortBy != "last_active"})
	if err != nil {
		return nil, err
	}
	return t.names(c).chats(list, a.IncludeLastMessage), nil
}

func (t *toolset) getChat(c call, a tools.GetChatArgs) (any, error) {
	chat, err := t.Store.GetChat(c.ctx, c.tenant, a.ChatJID)
	if errors.Is(err, store.ErrNotFound) {
		return (*tools.Chat)(nil), nil
	}
	if err != nil {
		return nil, err
	}
	out := t.names(c).chat(chat, a.IncludeLastMessage)
	return &out, nil
}

func (t *toolset) getDirectChatByContact(c call, a tools.PhoneArgs) (any, error) {
	list, err := t.Store.ListChatSummaries(c.ctx, c.tenant, store.ChatFilter{JIDContains: a.SenderPhoneNumber, ExcludeGroups: true, Limit: 1})
	if err != nil || len(list) == 0 {
		return (*tools.Chat)(nil), err
	}
	out := t.names(c).chat(list[0], true)
	return &out, nil
}

func (t *toolset) getContactChats(c call, a tools.GetContactChatsArgs) (any, error) {
	if a.Limit <= 0 {
		return []tools.Chat{}, nil
	}
	list, err := t.Store.ListChatSummaries(c.ctx, c.tenant, store.ChatFilter{Participant: a.JID, Limit: a.Limit, Offset: a.Page * a.Limit})
	if err != nil {
		return nil, err
	}
	return t.names(c).chats(list, true), nil
}

func (t *toolset) getLastInteraction(c call, a tools.JIDArgs) (any, error) {
	rows, err := t.Store.ListMessages(c.ctx, c.tenant, store.MessageFilter{Involving: a.JID, Limit: 1})
	if err != nil || len(rows) == 0 {
		return (*string)(nil), err
	}
	text := tools.FormatMessage(t.names(c).message(rows[0]))
	return &text, nil
}

// unreadTimeLayout is how list_unread_chats has always shown the time.
const unreadTimeLayout = "2006-01-02 15:04:05-07:00"

func (t *toolset) listUnreadChats(c call, a tools.LimitArgs) (any, error) {
	list, err := t.Store.UnreadChats(c.ctx, c.tenant, a.Limit)
	if err != nil {
		return nil, err
	}
	n := t.names(c)
	out := make([]tools.UnreadChat, len(list))
	for i, u := range list {
		out[i] = tools.UnreadChat{JID: u.JID, Name: n.chatName(u.JID, u.Name), UnreadCount: u.UnreadCount,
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
func (t *toolset) startCursor(c call) (cursor, error) {
	seq, err := t.Store.MaxSeq(c.ctx, c.tenant)
	since := time.Now().Add(-10 * time.Minute).Local().Format(cursorTimeLayout)
	at, _ := time.Parse(cursorTimeLayout, since)
	return cursor{seq: seq, since: at, raw: since}, err
}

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

func (t *toolset) waitForMessages(c call, a tools.WaitForMessagesArgs) (any, error) {
	release, ok := t.startWait(c.tenant)
	if !ok {
		return nil, fmt.Errorf("at most %d wait_for_messages calls may run at once for this account; wait for one to return",
			t.MaxWaitsPerTenant)
	}
	defer release()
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
			return tools.WaitResult{Messages: n.messages(found), Cursor: cur.String(), TimedOut: len(found) == 0}, nil
		}
		select {
		case <-c.ctx.Done():
			return nil, c.ctx.Err()
		case <-time.After(t.PollInterval):
		}
	}
}
