package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DeleteOlderThan deletes, for every tenant, the messages with a timestamp before cutoff, the
// polls (with their votes) created before cutoff, and the chats left without messages whose last
// activity is before cutoff. It returns how many messages it deleted. Contacts are kept: they are
// the address book synced from the phone, not conversation history, and the tools need them to
// name people; they go when the account is deleted.
//
// It lists the tenants (a table without row level security) and deletes each tenant's messages in
// its own WithTenant transaction. This keeps the service's role subject to row level security for
// every data access; a SECURITY DEFINER function would not help, because FORCE applies the policy
// to the table owner too, and a BYPASSRLS role is what the design avoids. With the closed beta's
// few tenants, one short transaction per tenant is cheap.
func (s *Store) DeleteOlderThan(ctx context.Context, cutoff time.Time) (int64, error) {
	rows, err := s.pool.Query(ctx, "SELECT id FROM tenants ORDER BY id")
	if err != nil {
		return 0, fmt.Errorf("store: list tenants: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return 0, fmt.Errorf("store: list tenants: %w", err)
	}

	var total int64
	for _, id := range ids {
		err := s.tenant(ctx, id, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, "DELETE FROM messages WHERE timestamp < $1", cutoff)
			if err != nil {
				return err
			}
			total += tag.RowsAffected()
			// Polls go with their votes (ON DELETE CASCADE).
			if _, err := tx.Exec(ctx, "DELETE FROM polls WHERE created_at < $1", cutoff); err != nil {
				return err
			}
			// A chat whose messages are all gone and that saw no activity in the window.
			_, err = tx.Exec(ctx, `DELETE FROM chats c WHERE (c.last_message_time IS NULL OR c.last_message_time < $1)
				AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.tenant_id = c.tenant_id AND m.chat_jid = c.jid)`, cutoff)
			return err
		})
		if err != nil {
			return total, fmt.Errorf("store: delete old messages: %w", err)
		}
	}
	return total, nil
}
