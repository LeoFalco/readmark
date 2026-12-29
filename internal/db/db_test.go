package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/LeoFalco/readmark/internal/db"
	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

func TestMigrateIsIdempotent(t *testing.T) {
	d := dbtest.Open(t)
	ctx := context.Background()
	count := func() int {
		var n int
		if err := d.Admin.QueryRow(ctx, "SELECT count(*) FROM schema_migrations").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	if before == 0 {
		t.Fatal("schema_migrations is empty after the first Migrate")
	}
	if err := db.Migrate(ctx, d.Admin); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if n := count(); n != before {
		t.Fatalf("schema_migrations has %d rows after the second Migrate, want %d", n, before)
	}
}

func TestWithTenantSetsLocalSetting(t *testing.T) {
	d := dbtest.Open(t)
	ctx := context.Background()
	id := uuid.New()

	var got string
	err := db.WithTenant(ctx, d.App, id, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT current_setting('app.tenant_id', true)").Scan(&got)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != id.String() {
		t.Fatalf("app.tenant_id = %q, want %q", got, id)
	}

	// The setting ends with the transaction, so a pooled connection does not keep it.
	conn, err := d.App.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	var after *string
	if err := conn.QueryRow(ctx, "SELECT NULLIF(current_setting('app.tenant_id', true), '')").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != nil {
		t.Fatalf("app.tenant_id leaked out of the transaction: %q", *after)
	}
}

func TestWithTenantRollsBackOnError(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	var id uuid.UUID
	if err := d.Admin.QueryRow(ctx, "INSERT INTO tenants DEFAULT VALUES RETURNING id").Scan(&id); err != nil {
		t.Fatal(err)
	}

	boom := errors.New("boom")
	err := db.WithTenant(ctx, d.App, id, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO chats (tenant_id, jid) VALUES ($1, 'x@s.whatsapp.net')", id); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	var n int
	if err := d.Admin.QueryRow(ctx, "SELECT count(*) FROM chats").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("chats has %d rows after rollback", n)
	}
}

func TestWithTenantRejectsNilTenant(t *testing.T) {
	d := dbtest.Open(t)
	err := db.WithTenant(context.Background(), d.App, uuid.Nil, func(pgx.Tx) error { return nil })
	if err == nil {
		t.Fatal("WithTenant accepted the nil tenant")
	}
}
