package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	// DefaultLimit is the page size when a filter does not set one.
	DefaultLimit = 20
	// MaxLimit caps the page size.
	MaxLimit = 500
)

// ChatFilter selects chats. Query matches the name or the JID, case-insensitively.
type ChatFilter struct {
	Query  string
	Limit  int
	Offset int
	// JIDContains keeps the chats whose JID contains it; ExcludeGroups drops the group chats.
	JIDContains   string
	ExcludeGroups bool
	// Participant keeps the chats that are jid or have a message whose sender is jid.
	Participant string
	// ByName sorts by name instead of the most recently active first.
	ByName bool
}

// MessageFilter selects messages. Zero fields do not filter. After and Before are exclusive.
// Query matches the content case-insensitively.
type MessageFilter struct {
	ChatJID string
	After   time.Time
	Before  time.Time
	Query   string
	// Sender is the user part of the sender JID.
	Sender string
	// Involving keeps the messages whose sender or chat is it.
	Involving string
	// Ascending returns the oldest first.
	Ascending bool
	Limit     int
	Offset    int
}

func page(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// likePattern escapes the LIKE wildcards in q and wraps it in %.
func likePattern(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

// ListChats returns the tenant's chats that match f, the most recently active first.
func (s *Store) ListChats(ctx context.Context, tenantID uuid.UUID, f ChatFilter) ([]Chat, error) {
	summaries, err := s.ListChatSummaries(ctx, tenantID, f)
	chats := make([]Chat, len(summaries))
	for i, c := range summaries {
		chats[i] = c.Chat
	}
	return chats, err
}

// ChatSummary is a chat with its newest message, if any.
type ChatSummary struct {
	Chat
	Last *Message
}

// ListChatSummaries is ListChats with each chat's newest message.
func (s *Store) ListChatSummaries(ctx context.Context, tenantID uuid.UUID, f ChatFilter) ([]ChatSummary, error) {
	limit, offset := page(f.Limit, f.Offset)
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.Query != "" {
		add("(c.name ILIKE $%[1]d OR c.jid ILIKE $%[1]d)", likePattern(f.Query))
	}
	if f.JIDContains != "" {
		add("c.jid LIKE $%d", likePattern(f.JIDContains))
	}
	if f.ExcludeGroups {
		where = append(where, "c.jid NOT LIKE '%@g.us'")
	}
	if f.Participant != "" {
		add("(c.jid = $%[1]d OR c.jid IN (SELECT chat_jid FROM messages WHERE sender = $%[1]d))", f.Participant)
	}
	query := `SELECT c.jid, COALESCE(c.name, ''), c.last_message_time, c.last_read, l.* FROM chats c
		LEFT JOIN LATERAL (SELECT ` + messageColumns + ` FROM messages m
			WHERE m.tenant_id = c.tenant_id AND m.chat_jid = c.jid ORDER BY m.timestamp DESC, m.id LIMIT 1) l ON true`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	order := "c.last_message_time DESC NULLS LAST, c.jid"
	if f.ByName {
		order = `c.name COLLATE "C" NULLS FIRST, c.jid`
	}
	args = append(args, limit, offset)
	query += fmt.Sprintf(" ORDER BY %s LIMIT $%d OFFSET $%d", order, len(args)-1, len(args))

	chats := []ChatSummary{}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		chats, err = pgx.CollectRows(rows, scanChatSummary)
		return err
	})
	return chats, err
}

func scanChatSummary(row pgx.CollectableRow) (ChatSummary, error) {
	var c ChatSummary
	var last *time.Time
	var id, chatJID, sender, content, mediaType, filename, url *string
	var ts, edited, deleted *time.Time
	var fromMe *bool
	var key, sha, encSha []byte
	var length, score, seq *int64
	err := row.Scan(&c.JID, &c.Name, &last, &c.LastRead,
		&id, &chatJID, &sender, &content, &ts, &fromMe, &mediaType, &filename, &url, &key, &sha, &encSha,
		&length, &score, &edited, &deleted, &seq)
	if last != nil {
		c.LastMessageTime = *last
	}
	if err == nil && id != nil {
		c.Last = &Message{ID: *id, ChatJID: *chatJID, Sender: *sender, Content: *content, Timestamp: *ts,
			IsFromMe: *fromMe, MediaType: *mediaType, Filename: *filename, URL: *url, MediaKey: key,
			FileSHA256: sha, FileEncSHA256: encSha, FileLength: uint64(*length), ForwardingScore: uint32(*score),
			EditedAt: edited, DeletedAt: deleted, Seq: *seq}
	}
	return c, err
}

// GetChat loads one chat with its newest message; the error is ErrNotFound when there is none.
func (s *Store) GetChat(ctx context.Context, tenantID uuid.UUID, jid string) (ChatSummary, error) {
	var c ChatSummary
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT c.jid, COALESCE(c.name, ''), c.last_message_time, c.last_read, l.* FROM chats c
			LEFT JOIN LATERAL (SELECT `+messageColumns+` FROM messages m
				WHERE m.tenant_id = c.tenant_id AND m.chat_jid = c.jid ORDER BY m.timestamp DESC, m.id LIMIT 1) l ON true
			WHERE c.jid = $1`, jid)
		if err != nil {
			return err
		}
		c, err = pgx.CollectExactlyOneRow(rows, scanChatSummary)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ChatSummary{}, ErrNotFound
	}
	return c, err
}

const messageColumns = `id, chat_jid, COALESCE(sender, ''), COALESCE(content, ''), timestamp, is_from_me,
	COALESCE(media_type, ''), COALESCE(filename, ''), COALESCE(url, ''), media_key, file_sha256, file_enc_sha256,
	COALESCE(file_length, 0), COALESCE(forwarding_score, 0), edited_at, deleted_at, seq`

func scanMessage(row pgx.Row) (Message, error) {
	var m Message
	var length, score int64
	err := row.Scan(&m.ID, &m.ChatJID, &m.Sender, &m.Content, &m.Timestamp, &m.IsFromMe,
		&m.MediaType, &m.Filename, &m.URL, &m.MediaKey, &m.FileSHA256, &m.FileEncSHA256,
		&length, &score, &m.EditedAt, &m.DeletedAt, &m.Seq)
	m.FileLength, m.ForwardingScore = uint64(length), uint32(score)
	return m, err
}

// ListMessages returns the tenant's messages that match f, the newest first.
func (s *Store) ListMessages(ctx context.Context, tenantID uuid.UUID, f MessageFilter) ([]Message, error) {
	limit, offset := page(f.Limit, f.Offset)
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.ChatJID != "" {
		add("chat_jid = $%d", f.ChatJID)
	}
	if !f.After.IsZero() {
		add("timestamp > $%d", f.After)
	}
	if !f.Before.IsZero() {
		add("timestamp < $%d", f.Before)
	}
	if f.Query != "" {
		add("content ILIKE $%d", likePattern(f.Query))
	}
	if f.Sender != "" {
		add("sender = $%d", f.Sender)
	}
	if f.Involving != "" {
		add("(sender = $%[1]d OR chat_jid = $%[1]d)", f.Involving)
	}
	query := "SELECT " + messageColumns + " FROM messages"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, limit, offset)
	order := "DESC"
	if f.Ascending {
		order = "ASC"
	}
	query += fmt.Sprintf(" ORDER BY timestamp %s, id LIMIT $%d OFFSET $%d", order, len(args)-1, len(args))

	messages := []Message{}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		messages, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Message, error) {
			return scanMessage(row)
		})
		return err
	})
	return messages, err
}

// GetMessage loads one message of the tenant; the error is ErrNotFound when there is none.
func (s *Store) GetMessage(ctx context.Context, tenantID uuid.UUID, chatJID, id string) (Message, error) {
	var m Message
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		m, err = scanMessage(tx.QueryRow(ctx,
			"SELECT "+messageColumns+" FROM messages WHERE chat_jid = $1 AND id = $2", chatJID, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	return m, err
}
