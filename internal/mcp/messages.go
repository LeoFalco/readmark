//go:build upstream

// Message and chat reads from the bridge SQLite database, which work with the bridge stopped.
package mcp

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const messageSelect = `
	SELECT m.timestamp, m.sender, c.name AS chat_name, m.content, m.is_from_me, m.chat_jid, m.id, m.media_type,
	       m.edited_at IS NOT NULL AS edited, m.deleted_at IS NOT NULL AS deleted, m.rowid
	FROM messages m LEFT JOIN chats c ON c.jid = m.chat_jid
`

const chatSelect = `
	SELECT c.jid, c.name, c.last_message_time,
	       m.content AS last_message, m.sender AS last_sender, m.is_from_me AS last_is_from_me
	FROM chats c
	LEFT JOIN messages m ON m.rowid = (SELECT rowid FROM messages WHERE chat_jid = c.jid ORDER BY timestamp DESC LIMIT 1)
`

// messageRow is a message with the columns that are not shown but drive further queries.
type messageRow struct {
	Message
	rowid int64
	// The stored timestamp, compared as text against the other rows of the chat.
	raw time.Time
}

func scanMessage(rows *sql.Rows) (messageRow, error) {
	var r messageRow
	var sender, content, storedChatName, mediaType sql.NullString
	err := rows.Scan(&r.raw, &sender, &storedChatName, &content, &r.IsFromMe, &r.ChatJID, &r.ID, &mediaType,
		&r.Edited, &r.Deleted, &r.rowid)
	if err != nil {
		return r, err
	}
	r.Timestamp = isoTime{r.raw}
	r.Sender, r.Content = sender.String, content.String
	if mediaType.Valid {
		r.MediaType = &mediaType.String
	}
	r.ChatName = chatName(r.ChatJID, storedChatName.String)
	if !r.IsFromMe {
		name := senderName(r.Sender)
		r.SenderName = &name
	}
	return r, nil
}

func queryMessages(query string, args ...any) ([]messageRow, error) {
	return messagesQuery(query, scanMessage, args...)
}

func plain(rows []messageRow) []Message {
	result := make([]Message, len(rows))
	for i, r := range rows {
		result[i] = r.Message
	}
	return result
}

func chatScanner(includeLastMessage bool) func(*sql.Rows) (Chat, error) {
	return func(rows *sql.Rows) (Chat, error) {
		var c Chat
		var name, lastMessage, lastSender sql.NullString
		var lastTime sql.NullTime
		var lastIsFromMe sql.NullBool
		if err := rows.Scan(&c.JID, &name, &lastTime, &lastMessage, &lastSender, &lastIsFromMe); err != nil {
			return c, err
		}
		c.Name = chatName(c.JID, name.String)
		if lastTime.Valid {
			c.LastMessageTime = &isoTime{lastTime.Time}
		}
		if includeLastMessage {
			if lastMessage.Valid {
				c.LastMessage = &lastMessage.String
			}
			if lastSender.Valid {
				c.LastSender = &lastSender.String
			}
			if lastIsFromMe.Valid {
				c.LastIsFromMe = &lastIsFromMe.Bool
			}
		}
		return c, nil
	}
}

// isoLayouts are the ISO-8601 forms accepted for the date filters; without an offset the time is local.
var isoLayouts = []string{
	"2006-01-02T15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04Z07:00", "2006-01-02T15:04", "2006-01-02 15:04", "2006-01-02",
}

func storedTimeParam(name, value string) (string, error) {
	for _, layout := range isoLayouts {
		if t, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return storedTime(t), nil
		}
	}
	return "", fmt.Errorf("invalid date format for '%s': %s (use ISO-8601)", name, value)
}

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

func listMessages(a ListMessagesArgs) (string, error) {
	var where []string
	var params []any
	if a.After != "" {
		p, err := storedTimeParam("after", a.After)
		if err != nil {
			return "", err
		}
		where, params = append(where, "m.timestamp > ?"), append(params, p)
	}
	if a.Before != "" {
		p, err := storedTimeParam("before", a.Before)
		if err != nil {
			return "", err
		}
		where, params = append(where, "m.timestamp < ?"), append(params, p)
	}
	if a.SenderPhoneNumber != "" {
		where, params = append(where, "m.sender = ?"), append(params, a.SenderPhoneNumber)
	}
	if a.ChatJID != "" {
		where, params = append(where, "m.chat_jid = ?"), append(params, a.ChatJID)
	}
	if a.Query != "" {
		where, params = append(where, "LOWER(m.content) LIKE LOWER(?)"), append(params, "%"+a.Query+"%")
	}
	query := messageSelect
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := queryMessages(query+" ORDER BY m.timestamp DESC LIMIT ? OFFSET ?",
		append(params, a.Limit, a.Page*a.Limit)...)
	if err != nil {
		return "", err
	}
	result := plain(rows)

	if a.IncludeContext {
		result = []Message{}
		for _, r := range rows {
			ctx, err := getMessageContext(GetMessageContextArgs{MessageID: r.ID, Before: a.ContextBefore, After: a.ContextAfter, ChatJID: r.ChatJID})
			if err != nil {
				return "", err
			}
			result = append(append(append(result, ctx.Before...), ctx.Message), ctx.After...)
		}
	}
	return formatMessagesList(result), nil
}

type GetMessageContextArgs struct {
	MessageID string `json:"message_id"`
	Before    int    `json:"before,omitempty"`
	After     int    `json:"after,omitempty"`
	ChatJID   string `json:"chat_jid,omitempty"`
}

func getMessageContext(a GetMessageContextArgs) (MessageContext, error) {
	query, params := messageSelect+" WHERE m.id = ?", []any{a.MessageID}
	if a.ChatJID != "" {
		query, params = query+" AND m.chat_jid = ?", append(params, a.ChatJID)
	}
	rows, err := queryMessages(query, params...)
	if err != nil {
		return MessageContext{}, err
	}
	if len(rows) == 0 {
		return MessageContext{}, fmt.Errorf("message with ID %s not found", a.MessageID)
	}
	target := rows[0]
	earlier, err := queryMessages(messageSelect+" WHERE m.chat_jid = ? AND m.timestamp < ? ORDER BY m.timestamp DESC LIMIT ?",
		target.ChatJID, target.raw, a.Before)
	if err != nil {
		return MessageContext{}, err
	}
	later, err := queryMessages(messageSelect+" WHERE m.chat_jid = ? AND m.timestamp > ? ORDER BY m.timestamp ASC LIMIT ?",
		target.ChatJID, target.raw, a.After)
	if err != nil {
		return MessageContext{}, err
	}
	return MessageContext{Message: target.Message, Before: plain(earlier), After: plain(later)}, nil
}

type ListChatsArgs struct {
	Query              string `json:"query,omitempty"`
	Limit              int    `json:"limit,omitempty"`
	Page               int    `json:"page,omitempty"`
	IncludeLastMessage bool   `json:"include_last_message,omitempty"`
	SortBy             string `json:"sort_by,omitempty"`
}

func listChats(a ListChatsArgs) ([]Chat, error) {
	query := chatSelect
	var params []any
	if a.Query != "" {
		query += " WHERE (LOWER(c.name) LIKE LOWER(?) OR c.jid LIKE ?)"
		params = append(params, "%"+a.Query+"%", "%"+a.Query+"%")
	}
	if a.SortBy == "last_active" {
		query += " ORDER BY c.last_message_time DESC"
	} else {
		query += " ORDER BY c.name"
	}
	return messagesQuery(query+" LIMIT ? OFFSET ?", chatScanner(a.IncludeLastMessage), append(params, a.Limit, a.Page*a.Limit)...)
}

type GetContactChatsArgs struct {
	JID   string `json:"jid"`
	Limit int    `json:"limit,omitempty"`
	Page  int    `json:"page,omitempty"`
}

func getContactChats(a GetContactChatsArgs) ([]Chat, error) {
	return messagesQuery(chatSelect+`
		WHERE c.jid IN (SELECT chat_jid FROM messages WHERE sender = ? OR chat_jid = ?)
		ORDER BY c.last_message_time DESC
		LIMIT ? OFFSET ?`, chatScanner(true), a.JID, a.JID, a.Limit, a.Page*a.Limit)
}

func getLastInteraction(jid string) (*string, error) {
	rows, err := queryMessages(messageSelect+" WHERE m.sender = ? OR m.chat_jid = ? ORDER BY m.timestamp DESC LIMIT 1", jid, jid)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	text := formatMessage(rows[0].Message)
	return &text, nil
}

func firstChat(chats []Chat, err error) (*Chat, error) {
	if err != nil || len(chats) == 0 {
		return nil, err
	}
	return &chats[0], nil
}

func getChat(chatJID string, includeLastMessage bool) (*Chat, error) {
	return firstChat(messagesQuery(chatSelect+" WHERE c.jid = ?", chatScanner(includeLastMessage), chatJID))
}

func getDirectChatByContact(phone string) (*Chat, error) {
	return firstChat(messagesQuery(chatSelect+" WHERE c.jid LIKE ? AND c.jid NOT LIKE '%@g.us' LIMIT 1",
		chatScanner(true), "%"+phone+"%"))
}

func listUnreadChats(limit int) ([]UnreadChat, error) {
	return messagesQuery(`
		SELECT u.chat_jid, c.name, COUNT(*), MAX(u.timestamp) AS last
		FROM unread_messages u LEFT JOIN chats c ON c.jid = u.chat_jid
		GROUP BY u.chat_jid
		ORDER BY last DESC
		LIMIT ?`, func(rows *sql.Rows) (UnreadChat, error) {
		var u UnreadChat
		var name sql.NullString
		err := rows.Scan(&u.JID, &name, &u.UnreadCount, &u.LastMessageTime)
		u.Name = chatName(u.JID, name.String)
		return u, err
	}, limit)
}

// startCursor is an opaque cursor "<rowid>|<since>" that skips everything already in the database.
func startCursor() string {
	rows, err := messagesQuery("SELECT COALESCE(MAX(rowid), 0) FROM messages", func(rows *sql.Rows) (int64, error) {
		var n int64
		return n, rows.Scan(&n)
	})
	var lastRowid int64
	// Before the bridge's first start there is no database yet: everything it stores later is new.
	if err == nil {
		lastRowid = rows[0]
	}
	// 10 minutes back so a message sent just before the cursor but delivered after it is not lost.
	return fmt.Sprintf("%d|%s", lastRowid, storedTime(time.Now().Add(-10*time.Minute)))
}

// fetchNewMessages returns the incoming messages after the cursor, optionally limited to chats
// (a person's phone/@lid pair counts as one; none means all chats).
func fetchNewMessages(chatJIDs []string, cursor string) ([]Message, string, error) {
	rowidText, since, ok := strings.Cut(cursor, "|")
	lastRowid, err := strconv.ParseInt(strings.TrimSpace(rowidText), 10, 64)
	if !ok || err != nil {
		return nil, cursor, fmt.Errorf("invalid cursor: %s", cursor)
	}
	query := messageSelect + " WHERE m.rowid > ? AND m.timestamp >= ? AND m.is_from_me = 0 AND m.deleted_at IS NULL"
	params := []any{lastRowid, since}
	if len(chatJIDs) > 0 {
		wanted := expandJIDs(chatJIDs)
		query += " AND m.chat_jid IN (" + strings.TrimSuffix(strings.Repeat("?,", len(wanted)), ",") + ")"
		for _, jid := range wanted {
			params = append(params, jid)
		}
	}
	rows, err := queryMessages(query+" ORDER BY m.rowid", params...)
	if err != nil {
		return nil, cursor, err
	}
	if len(rows) > 0 {
		lastRowid = rows[len(rows)-1].rowid
	}
	return plain(rows), fmt.Sprintf("%d|%s", lastRowid, since), nil
}

// follow hands each new incoming message to deliver until the context ends or deliver fails. A failed
// poll is reported on stderr, which never carries messages, and retried on the next one.
func follow(ctx context.Context, chatJIDs []string, cursor string, interval time.Duration, deliver func(Message) error) error {
	for {
		found, next, err := fetchNewMessages(chatJIDs, cursor)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Watch error: %v\n", err)
		}
		cursor = next
		for _, m := range found {
			if err := deliver(m); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

var pollInterval = time.Second

type WaitForMessagesArgs struct {
	ChatJIDs       []string `json:"chat_jids,omitempty"`
	TimeoutSeconds float64  `json:"timeout_seconds,omitempty"`
	Cursor         string   `json:"cursor,omitempty"`
}

// waitForMessages polls until incoming messages arrive or the timeout passes; the returned cursor resumes from there.
func waitForMessages(ctx context.Context, a WaitForMessagesArgs) (WaitResult, error) {
	cursor := a.Cursor
	if cursor == "" {
		cursor = startCursor()
	}
	deadline := time.Now().Add(time.Duration(a.TimeoutSeconds * float64(time.Second)))
	for {
		found, next, err := fetchNewMessages(a.ChatJIDs, cursor)
		if err != nil {
			return WaitResult{}, err
		}
		cursor = next
		if len(found) > 0 || !time.Now().Before(deadline) {
			return WaitResult{Messages: found, Cursor: cursor, TimedOut: len(found) == 0}, nil
		}
		select {
		case <-ctx.Done():
			return WaitResult{}, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}
