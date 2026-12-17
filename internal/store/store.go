// Package store keeps each tenant's chats, messages and contacts. Every per-tenant call runs through
// db.WithTenant, so row level security limits it to that tenant's rows.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/LeoFalco/hub/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned when a requested row does not exist for the tenant.
var ErrNotFound = errors.New("store: not found")

// Store reads and writes tenant data.
type Store struct {
	pool *pgxpool.Pool
}

// New returns a Store on pool. The pool's role must not bypass row level security in production.
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

func (s *Store) tenant(ctx context.Context, tenantID uuid.UUID, fn func(pgx.Tx) error) error {
	return db.WithTenant(ctx, s.pool, tenantID, fn)
}

// Chat is a row of chats.
type Chat struct {
	JID             string
	Name            string
	LastMessageTime time.Time
	LastRead        *time.Time
}

// Message is a row of messages. Sender is the user part of the sender JID.
type Message struct {
	ID              string
	ChatJID         string
	Sender          string
	Content         string
	Timestamp       time.Time
	IsFromMe        bool
	MediaType       string
	Filename        string
	URL             string
	MediaKey        []byte
	FileSHA256      []byte
	FileEncSHA256   []byte
	FileLength      uint64
	ForwardingScore uint32
	EditedAt        *time.Time
	DeletedAt       *time.Time
	// Seq orders the messages by when they were first stored. It is set on reads only.
	Seq int64
}

// Contact is a row of contacts, the address book synced from the phone.
type Contact struct {
	JID          string
	FirstName    string
	FullName     string
	PushName     string
	BusinessName string
}

// StoreChat creates the chat or updates its name and last message time. It never clears last_read.
func (s *Store) StoreChat(ctx context.Context, tenantID uuid.UUID, c Chat) error {
	return s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO chats (tenant_id, jid, name, last_message_time) VALUES ($1, $2, NULLIF($3, ''), $4)
			 ON CONFLICT (tenant_id, jid) DO UPDATE SET
				name = COALESCE(excluded.name, chats.name),
				last_message_time = GREATEST(excluded.last_message_time, chats.last_message_time)`,
			tenantID, c.JID, c.Name, nullTime(c.LastMessageTime))
		return err
	})
}

// StoreMessage stores or updates a message, creating its chat when missing. A message delivered
// again (history sync) keeps its edited text and its forwarding score, and a deleted one stays
// deleted.
func (s *Store) StoreMessage(ctx context.Context, tenantID uuid.UUID, m Message) error {
	return s.StoreMessages(ctx, tenantID, []Message{m})
}

// StoreMessages stores several messages as StoreMessage does, in one transaction.
func (s *Store) StoreMessages(ctx context.Context, tenantID uuid.UUID, msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	return s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		for _, m := range msgs {
			if err := putMessage(ctx, tx, tenantID, m); err != nil {
				return err
			}
		}
		return nil
	})
}

func putMessage(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, m Message) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO chats (tenant_id, jid) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		tenantID, m.ChatJID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO messages
		(tenant_id, id, chat_jid, sender, content, timestamp, is_from_me, media_type, filename, url,
		 media_key, file_sha256, file_enc_sha256, file_length, forwarding_score)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), NULLIF($10, ''),
		 $11, $12, $13, NULLIF($14, 0), NULLIF($15, 0))
		ON CONFLICT (tenant_id, chat_jid, id) DO UPDATE SET
			sender = excluded.sender,
			content = CASE WHEN messages.edited_at IS NULL THEN excluded.content ELSE messages.content END,
			timestamp = excluded.timestamp, is_from_me = excluded.is_from_me,
			media_type = excluded.media_type, filename = excluded.filename, url = excluded.url,
			media_key = excluded.media_key, file_sha256 = excluded.file_sha256,
			file_enc_sha256 = excluded.file_enc_sha256, file_length = excluded.file_length,
			forwarding_score = COALESCE(excluded.forwarding_score, messages.forwarding_score)
		WHERE messages.deleted_at IS NULL`,
		tenantID, m.ID, m.ChatJID, m.Sender, m.Content, m.Timestamp, m.IsFromMe, m.MediaType, m.Filename, m.URL,
		m.MediaKey, m.FileSHA256, m.FileEncSHA256, int64(m.FileLength), int64(m.ForwardingScore))
	return err
}

// UpsertContact creates or replaces a contact's names. An empty name keeps the stored one.
func (s *Store) UpsertContact(ctx context.Context, tenantID uuid.UUID, c Contact) error {
	return s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO contacts (tenant_id, jid, first_name, full_name, push_name, business_name)
			 VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''))
			 ON CONFLICT (tenant_id, jid) DO UPDATE SET
				first_name = COALESCE(excluded.first_name, contacts.first_name),
				full_name = COALESCE(excluded.full_name, contacts.full_name),
				push_name = COALESCE(excluded.push_name, contacts.push_name),
				business_name = COALESCE(excluded.business_name, contacts.business_name),
				updated_at = now()`,
			tenantID, c.JID, c.FirstName, c.FullName, c.PushName, c.BusinessName)
		return err
	})
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
