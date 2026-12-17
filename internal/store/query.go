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
}

// MessageFilter selects messages. Zero fields do not filter. After and Before are exclusive.
// Query matches the content case-insensitively.
type MessageFilter struct {
	ChatJID string
	After   time.Time
	Before  time.Time
	Query   string
	Limit   int
	Offset  int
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

// ListChats returns the tenant's chats, the most recently active first.
func (s *Store) ListChats(ctx context.Context, tenantID uuid.UUID, f ChatFilter) ([]Chat, error) {
	limit, offset := page(f.Limit, f.Offset)
	query := `SELECT jid, COALESCE(name, ''), last_message_time, last_read FROM chats`
	var args []any
	if f.Query != "" {
		args = append(args, likePattern(f.Query))
		query += ` WHERE name ILIKE $1 OR jid ILIKE $1`
	}
	args = append(args, limit, offset)
	query += fmt.Sprintf(` ORDER BY last_message_time DESC NULLS LAST, jid LIMIT $%d OFFSET $%d`, len(args)-1, len(args))

	chats := []Chat{}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		chats, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Chat, error) {
			var c Chat
			var last *time.Time
			err := row.Scan(&c.JID, &c.Name, &last, &c.LastRead)
			if last != nil {
				c.LastMessageTime = *last
			}
			return c, err
		})
		return err
	})
	return chats, err
}

const messageColumns = `id, chat_jid, COALESCE(sender, ''), COALESCE(content, ''), timestamp, is_from_me,
	COALESCE(media_type, ''), COALESCE(filename, ''), COALESCE(url, ''), media_key, file_sha256, file_enc_sha256,
	COALESCE(file_length, 0), COALESCE(forwarding_score, 0), edited_at, deleted_at`

func scanMessage(row pgx.Row) (Message, error) {
	var m Message
	var length, score int64
	err := row.Scan(&m.ID, &m.ChatJID, &m.Sender, &m.Content, &m.Timestamp, &m.IsFromMe,
		&m.MediaType, &m.Filename, &m.URL, &m.MediaKey, &m.FileSHA256, &m.FileEncSHA256,
		&length, &score, &m.EditedAt, &m.DeletedAt)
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
	query := "SELECT " + messageColumns + " FROM messages"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	args = append(args, limit, offset)
	query += fmt.Sprintf(" ORDER BY timestamp DESC, id LIMIT $%d OFFSET $%d", len(args)-1, len(args))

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
