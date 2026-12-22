package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// FindMessage loads the message with id, in chatJID when it is not empty; with the same ID in
// several chats it returns the newest. The error is ErrNotFound when there is none.
func (s *Store) FindMessage(ctx context.Context, tenantID uuid.UUID, id, chatJID string) (Message, error) {
	var m Message
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		m, err = scanMessage(tx.QueryRow(ctx, "SELECT "+messageColumns+` FROM messages
			WHERE id = $1 AND ($2 = '' OR chat_jid = $2) ORDER BY timestamp DESC LIMIT 1`, id, chatJID))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	return m, err
}

func (s *Store) OldestMessage(ctx context.Context, tenantID uuid.UUID, chatJID string) (Message, error) {
	msgs, err := s.ListMessages(ctx, tenantID, MessageFilter{ChatJID: chatJID, Ascending: true, Limit: 1})
	if err != nil {
		return Message{}, err
	}
	if len(msgs) == 0 {
		return Message{}, ErrNotFound
	}
	return msgs[0], nil
}

func (s *Store) CountBefore(ctx context.Context, tenantID uuid.UUID, chatJID string, before time.Time) (int, error) {
	var n int
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT count(*) FROM messages WHERE chat_jid = $1 AND timestamp < $2", chatJID, before).Scan(&n)
	})
	return n, err
}

// unreadWhere selects the incoming messages after the owner's last read of their chat or the
// owner's last message in it, whichever is later. It needs the chat as c and the message as m.
const unreadWhere = `NOT m.is_from_me AND m.timestamp > GREATEST(
	COALESCE(c.last_read, '-infinity'),
	COALESCE((SELECT max(o.timestamp) FROM messages o
		WHERE o.tenant_id = m.tenant_id AND o.chat_jid = m.chat_jid AND o.is_from_me), '-infinity'))`

type UnreadChat struct {
	JID         string
	Name        string
	UnreadCount int
	LastMessage time.Time
}

func (s *Store) UnreadChats(ctx context.Context, tenantID uuid.UUID, limit int) ([]UnreadChat, error) {
	limit, _ = page(limit, 0)
	chats := []UnreadChat{}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT m.chat_jid, COALESCE(c.name, ''), count(*), max(m.timestamp) AS last
			FROM messages m JOIN chats c ON c.tenant_id = m.tenant_id AND c.jid = m.chat_jid
			WHERE `+unreadWhere+`
			GROUP BY m.chat_jid, c.name ORDER BY last DESC, m.chat_jid LIMIT $1`, limit)
		if err != nil {
			return err
		}
		chats, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (UnreadChat, error) {
			var u UnreadChat
			return u, row.Scan(&u.JID, &u.Name, &u.UnreadCount, &u.LastMessage)
		})
		return err
	})
	return chats, err
}

func (s *Store) UnreadMessages(ctx context.Context, tenantID uuid.UUID, chatJID string) ([]Message, error) {
	msgs := []Message{}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+messageColumns+` FROM messages m
			JOIN chats c ON c.tenant_id = m.tenant_id AND c.jid = m.chat_jid
			WHERE m.chat_jid = $1 AND `+unreadWhere+` ORDER BY m.timestamp, m.id`, chatJID)
		if err != nil {
			return err
		}
		msgs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Message, error) { return scanMessage(row) })
		return err
	})
	return msgs, err
}

func (s *Store) MaxSeq(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var n int64
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT COALESCE(max(seq), 0) FROM messages").Scan(&n)
	})
	return n, err
}

func (s *Store) NewIncoming(ctx context.Context, tenantID uuid.UUID, afterSeq int64, since time.Time, chats []string) ([]Message, error) {
	msgs := []Message{}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT "+messageColumns+` FROM messages
			WHERE seq > $1 AND timestamp >= $2 AND NOT is_from_me AND deleted_at IS NULL
			AND (cardinality($3::text[]) = 0 OR chat_jid = ANY($3)) ORDER BY seq LIMIT $4`,
			afterSeq, since, nonNil(chats), MaxLimit)
		if err != nil {
			return err
		}
		msgs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Message, error) { return scanMessage(row) })
		return err
	})
	return msgs, err
}

func (s *Store) SearchContacts(ctx context.Context, tenantID uuid.UUID, query string, limit int) ([]Contact, error) {
	limit, _ = page(limit, 0)
	contacts := []Contact{}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT jid, COALESCE(first_name, ''), COALESCE(full_name, ''), COALESCE(push_name, ''),
			COALESCE(business_name, '') FROM contacts
			WHERE full_name ILIKE $1 OR push_name ILIKE $1 OR business_name ILIKE $1 OR jid ILIKE $1
			ORDER BY jid LIMIT $2`, likePattern(query), limit)
		if err != nil {
			return err
		}
		contacts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Contact, error) {
			var c Contact
			return c, row.Scan(&c.JID, &c.FirstName, &c.FullName, &c.PushName, &c.BusinessName)
		})
		return err
	})
	return contacts, err
}

// Names is what the store knows to call a JID: the chat's stored name and the address book name
// (full name, else push name, else business name).
type Names struct {
	Chat    string
	Contact string
}

func (s *Store) LookupNames(ctx context.Context, tenantID uuid.UUID, jids []string) (map[string]Names, error) {
	names := map[string]Names{}
	if len(jids) == 0 {
		return names, nil
	}
	err := s.tenant(ctx, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT j.jid, COALESCE(ch.name, ''),
			COALESCE(NULLIF(co.full_name, ''), NULLIF(co.push_name, ''), NULLIF(co.business_name, ''), '')
			FROM unnest($1::text[]) AS j(jid)
			LEFT JOIN chats ch ON ch.jid = j.jid
			LEFT JOIN contacts co ON co.jid = j.jid
			WHERE ch.jid IS NOT NULL OR co.jid IS NOT NULL`, jids)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var jid string
			var n Names
			if err := rows.Scan(&jid, &n.Chat, &n.Contact); err != nil {
				return err
			}
			names[jid] = n
		}
		return rows.Err()
	})
	return names, err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
