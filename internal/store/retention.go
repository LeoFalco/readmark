package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// DeleteOlderThan deletes, for every tenant, the messages with a timestamp before cutoff, and
// returns how many it deleted.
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
			total += tag.RowsAffected()
			return err
		})
		if err != nil {
			return total, fmt.Errorf("store: delete old messages: %w", err)
		}
	}
	return total, nil
}
