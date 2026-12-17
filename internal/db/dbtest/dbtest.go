// Package dbtest gives integration tests a migrated Postgres database of their own.
//
// A test package calls Main from TestMain; it creates a fresh database on the server at
// HUB_TEST_DATABASE_URL, applies the migrations, and drops the database when the package's tests
// end. Tests call Open, which skips when the variable is unset, or fails when CI=true.
//
// The App pool runs as the non-superuser role hub_app, so row level security applies to it the way
// it does to the service in production. Superusers bypass row level security even when forced.
package dbtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/LeoFalco/hub/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EnvURL names the variable with the URL of a server where the tests may create databases.
const EnvURL = "HUB_TEST_DATABASE_URL"

// AppRole is the non-superuser role the App pool runs as.
const AppRole = "hub_app"

// DB is the package's test database.
type DB struct {
	// URL connects to the test database as the server's (superuser) user.
	URL string
	// Admin is a pool as the superuser: it bypasses row level security.
	Admin *pgxpool.Pool
	// App is a pool whose connections run SET ROLE hub_app: row level security applies.
	App *pgxpool.Pool
}

var (
	shared  *DB
	initErr error
)

// Main runs the package's tests with a fresh database and exits. Use it from TestMain.
func Main(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	base := os.Getenv(EnvURL)
	if base == "" {
		return m.Run() // Open skips or fails each test
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	name, cleanup, err := create(ctx, base)
	if err != nil {
		initErr = err
		return m.Run()
	}
	defer cleanup()

	shared, initErr = setup(ctx, withDatabase(base, name))
	if initErr == nil {
		defer shared.Admin.Close()
		defer shared.App.Close()
	}
	return m.Run()
}

// Open returns the package's test database. It needs Main in TestMain.
func Open(t testing.TB) *DB {
	t.Helper()
	if os.Getenv(EnvURL) == "" {
		if os.Getenv("CI") == "true" {
			t.Fatalf("%s is not set; run scripts/test-db.sh", EnvURL)
		}
		t.Skipf("%s is not set; run scripts/test-db.sh to run this test", EnvURL)
	}
	if initErr != nil {
		t.Fatalf("test database: %v", initErr)
	}
	if shared == nil {
		t.Fatal("dbtest.Open needs dbtest.Main in TestMain")
	}
	return shared
}

// create makes a new database with a random name and returns a function that drops it.
func create(ctx context.Context, base string) (string, func(), error) {
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		return "", nil, err
	}
	name := "hub_test_" + hex.EncodeToString(suffix)

	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		return "", nil, fmt.Errorf("connect to %s: %w", EnvURL, err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return "", nil, fmt.Errorf("create database: %w", err)
	}
	// Roles belong to the server, so packages running in parallel may race to create it.
	if _, err := conn.Exec(ctx, `DO $$ BEGIN
		CREATE ROLE `+AppRole+` NOLOGIN NOSUPERUSER NOBYPASSRLS;
	EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
	END $$`); err != nil {
		return "", nil, fmt.Errorf("create role: %w", err)
	}

	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		conn, err := pgx.Connect(ctx, base)
		if err != nil {
			return
		}
		defer conn.Close(ctx)
		conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	}
	return name, cleanup, nil
}

func setup(ctx context.Context, dbURL string) (*DB, error) {
	admin, err := db.Open(ctx, dbURL)
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(ctx, admin); err != nil {
		admin.Close()
		return nil, err
	}
	if _, err := admin.Exec(ctx, `
		GRANT USAGE ON SCHEMA public TO `+AppRole+`;
		GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO `+AppRole); err != nil {
		admin.Close()
		return nil, fmt.Errorf("grant %s: %w", AppRole, err)
	}

	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		admin.Close()
		return nil, err
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+AppRole)
		return err
	}
	app, err := db.OpenConfig(ctx, cfg)
	if err != nil {
		admin.Close()
		return nil, err
	}
	return &DB{URL: dbURL, Admin: admin, App: app}, nil
}

// withDatabase returns base with its database replaced by name.
func withDatabase(base, name string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	u.Path = "/" + name
	return u.String()
}

// Reset empties every tenant table, for tests that need a clean slate within the package.
func (d *DB) Reset(t testing.TB) {
	t.Helper()
	if _, err := d.Admin.Exec(context.Background(), "TRUNCATE tenants CASCADE"); err != nil {
		t.Fatalf("reset: %v", err)
	}
}
