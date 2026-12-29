package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/db"
	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestRowLevelSecurityIsolatesTenants proves, as the non-superuser role readmark_app, that a tenant sees
// and writes only its own rows.
func TestRowLevelSecurityIsolatesTenants(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	a, b := newTenant(t, d), newTenant(t, d)
	at := time.Now().UTC()

	var role string
	var super, bypass bool
	if err := d.App.QueryRow(ctx,
		"SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user").Scan(&role, &super, &bypass); err != nil {
		t.Fatal(err)
	}
	if role != dbtest.AppRole || super || bypass {
		t.Fatalf("App pool runs as %q (superuser %t, bypassrls %t), want plain %s", role, super, bypass, dbtest.AppRole)
	}

	for tenant, chat := range map[uuid.UUID]string{a: "a@s.whatsapp.net", b: "b@s.whatsapp.net"} {
		if err := s.StoreChat(ctx, tenant, store.Chat{JID: chat, Name: "chat", LastMessageTime: at}); err != nil {
			t.Fatal(err)
		}
		mustStore(t, s, tenant, store.Message{ID: "m-" + chat, ChatJID: chat, Content: "secret", Timestamp: at})
		if err := s.UpsertContact(ctx, tenant, store.Contact{JID: chat, FullName: "name"}); err != nil {
			t.Fatal(err)
		}
	}

	// The superuser sees both tenants, so the rows are there.
	var total int
	if err := d.Admin.QueryRow(ctx, "SELECT count(*) FROM messages").Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 2 {
		t.Fatalf("superuser sees %d messages, want 2", total)
	}

	t.Run("select shows only the tenant's rows", func(t *testing.T) {
		err := db.WithTenant(ctx, d.App, a, func(tx pgx.Tx) error {
			for _, table := range []string{"chats", "messages", "contacts"} {
				var own, other int
				if err := tx.QueryRow(ctx, "SELECT count(*) FILTER (WHERE tenant_id = $1), count(*) FILTER (WHERE tenant_id <> $1) FROM "+table, a).Scan(&own, &other); err != nil {
					return err
				}
				if own != 1 || other != 0 {
					t.Errorf("%s as A: own %d, other %d; want 1, 0", table, own, other)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := s.ListMessages(ctx, a, store.MessageFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 || msgs[0].ChatJID != "a@s.whatsapp.net" {
			t.Fatalf("A lists %+v", msgs)
		}
		if _, err := s.GetMessage(ctx, a, "b@s.whatsapp.net", "m-b@s.whatsapp.net"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("A reading B's message: err = %v, want ErrNotFound", err)
		}
	})

	t.Run("insert for another tenant is rejected", func(t *testing.T) {
		for _, q := range []string{
			"INSERT INTO chats (tenant_id, jid) VALUES ($1, 'x@s.whatsapp.net')",
			"INSERT INTO contacts (tenant_id, jid) VALUES ($1, 'x@s.whatsapp.net')",
			"INSERT INTO messages (tenant_id, id, chat_jid, timestamp) VALUES ($1, 'x', 'b@s.whatsapp.net', now())",
		} {
			err := db.WithTenant(ctx, d.App, a, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, q, b)
				return err
			})
			requireRLSViolation(t, q, err)
		}
	})

	t.Run("update cannot reach or move rows to another tenant", func(t *testing.T) {
		err := db.WithTenant(ctx, d.App, a, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, "UPDATE messages SET content = 'hijacked' WHERE tenant_id = $1", b)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 0 {
				t.Errorf("A updated %d of B's messages", tag.RowsAffected())
			}
			tag, err = tx.Exec(ctx, "DELETE FROM messages WHERE tenant_id = $1", b)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 0 {
				t.Errorf("A deleted %d of B's messages", tag.RowsAffected())
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		err = db.WithTenant(ctx, d.App, a, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "UPDATE contacts SET tenant_id = $1", b)
			return err
		})
		requireRLSViolation(t, "UPDATE contacts SET tenant_id = B", err)
	})

	t.Run("no tenant set sees nothing", func(t *testing.T) {
		// Use a connection that already ran a tenant transaction, so the setting exists but is reset.
		conn, err := d.App.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "SELECT set_config('app.tenant_id', $1, true)", a.String()); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"chats", "messages", "contacts"} {
			var n int
			if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
				t.Fatalf("%s without tenant: %v", table, err)
			}
			if n != 0 {
				t.Errorf("%s without tenant: %d rows visible", table, n)
			}
		}
		_, err = conn.Exec(ctx, "INSERT INTO chats (tenant_id, jid) VALUES ($1, 'y@s.whatsapp.net')", a)
		requireRLSViolation(t, "insert without tenant", err)
	})
}

func requireRLSViolation(t *testing.T, what string, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Errorf("%s: err = %v, want row level security violation (42501)", what, err)
	}
}

// TestUsersRowLevelSecurity checks the users policy: a tenant sees its users, the login sees only
// the identity it authenticates, and nobody writes a user of another tenant.
func TestUsersRowLevelSecurity(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	a, b := newTenant(t, d), newTenant(t, d)
	for tenant, subject := range map[uuid.UUID]string{a: "ga", b: "gb"} {
		if _, err := d.Admin.Exec(ctx, "INSERT INTO users (tenant_id, provider, provider_user_id) VALUES ($1, 'github', $2)",
			tenant, subject); err != nil {
			t.Fatal(err)
		}
	}
	count := func(tx pgx.Tx) (own, other int) {
		if err := tx.QueryRow(ctx, "SELECT count(*) FILTER (WHERE tenant_id = $1), count(*) FILTER (WHERE tenant_id <> $1) FROM users",
			a).Scan(&own, &other); err != nil {
			t.Fatal(err)
		}
		return own, other
	}

	if err := db.WithTenant(ctx, d.App, a, func(tx pgx.Tx) error {
		if own, other := count(tx); own != 1 || other != 0 {
			t.Errorf("as A: own %d, other %d", own, other)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	err := db.WithTenant(ctx, d.App, a, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO users (tenant_id, provider, provider_user_id) VALUES ($1, 'google', 'x')", b)
		return err
	})
	requireRLSViolation(t, "insert user of B", err)

	// The login lookup finds only the identity it names, before it knows the tenant.
	err = pgx.BeginFunc(ctx, d.App, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('app.login_subject', 'github:gb', true)"); err != nil {
			return err
		}
		var tenant uuid.UUID
		var n int
		if err := tx.QueryRow(ctx, "SELECT min(tenant_id::text)::uuid, count(*) FROM users").Scan(&tenant, &n); err != nil {
			return err
		}
		if n != 1 || tenant != b {
			t.Errorf("login lookup sees %d users (tenant %s), want only B's", n, tenant)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var n int
	if err := d.App.QueryRow(ctx, "SELECT count(*) FROM users").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("without tenant or login subject: %d users visible", n)
	}
}

// TestPollsRowLevelSecurity proves tenant A neither reads nor writes tenant B's polls and votes.
func TestPollsRowLevelSecurity(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	s := store.New(d.App)
	a, b := newTenant(t, d), newTenant(t, d)
	now := time.Now().UTC()
	const chat = "120363000000000001@g.us"
	if err := s.StorePoll(ctx, b, store.Poll{ID: "pb", ChatJID: chat, Question: "B's poll", Options: []string{"x", "y"}, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StorePollVote(ctx, b, store.PollVote{PollID: "pb", Voter: "1", Options: []string{"x"}, VotedAt: now}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.GetPoll(ctx, a, "pb", chat); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("A reads B's poll: %v", err)
	}
	if votes, err := s.PollVotes(ctx, a, "pb"); err != nil || len(votes) != 0 {
		t.Errorf("A reads B's votes: %v %v", votes, err)
	}
	err := db.WithTenant(ctx, d.App, a, func(tx pgx.Tx) error {
		for _, table := range []string{"polls", "poll_votes"} {
			var n int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
				return err
			}
			if n != 0 {
				t.Errorf("A sees %d rows of %s", n, table)
			}
		}
		tag, err := tx.Exec(ctx, "UPDATE poll_votes SET options = NULL")
		if err == nil && tag.RowsAffected() != 0 {
			t.Errorf("A updated %d of B's votes", tag.RowsAffected())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.WithTenant(ctx, d.App, a, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "INSERT INTO poll_votes (tenant_id, poll_id, voter, voted_at) VALUES ($1, 'pb', '2', now())", b)
		return err
	})
	requireRLSViolation(t, "insert vote of B", err)
	// B still sees its own.
	if votes, err := s.PollVotes(ctx, b, "pb"); err != nil || len(votes) != 1 {
		t.Errorf("B's votes: %v %v", votes, err)
	}
}
