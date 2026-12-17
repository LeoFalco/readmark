package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/LeoFalco/hub/internal/db"
	"github.com/LeoFalco/hub/internal/db/dbtest"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestEnsureNoRLSBypass(t *testing.T) {
	d := dbtest.Open(t)
	ctx := context.Background()
	t.Setenv(db.EnvAllowRLSBypass, "")

	if err := db.EnsureNoRLSBypass(ctx, d.App); err != nil {
		t.Fatalf("plain role refused: %v", err)
	}
	if err := db.EnsureNoRLSBypass(ctx, d.Admin); !errors.Is(err, db.ErrRLSBypass) {
		t.Fatalf("superuser: err = %v, want ErrRLSBypass", err)
	}

	// A role that is not a superuser but has BYPASSRLS is refused too.
	if _, err := d.Admin.Exec(ctx, `DO $$ BEGIN
		CREATE ROLE hub_bypass NOLOGIN NOSUPERUSER BYPASSRLS;
	EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
	END $$`); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(d.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE hub_bypass")
		return err
	}
	bypass, err := db.OpenConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer bypass.Close()
	if err := db.EnsureNoRLSBypass(ctx, bypass); !errors.Is(err, db.ErrRLSBypass) {
		t.Fatalf("bypassrls role: err = %v, want ErrRLSBypass", err)
	}

	t.Setenv(db.EnvAllowRLSBypass, "1")
	if err := db.EnsureNoRLSBypass(ctx, d.Admin); err != nil {
		t.Fatalf("escape hatch ignored: %v", err)
	}
}
