package db

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
)

// EnvAllowRLSBypass names the variable that, set to "1", lets EnsureNoRLSBypass accept a role
// that bypasses row level security. It is for local development against a superuser only.
const EnvAllowRLSBypass = "HUB_ALLOW_RLS_BYPASS"

// ErrRLSBypass is returned by EnsureNoRLSBypass for a role that row level security does not bind.
var ErrRLSBypass = errors.New("db: the database role bypasses row level security")

// EnsureNoRLSBypass fails when the pool's role is a superuser or has BYPASSRLS: for such a role
// the tenant policies do not apply, so one tenant could read another's data. The service calls it
// at startup. Setting HUB_ALLOW_RLS_BYPASS=1 skips the check.
func EnsureNoRLSBypass(ctx context.Context, pool *pgxpool.Pool) error {
	var role string
	var super, bypass bool
	if err := pool.QueryRow(ctx,
		"SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user").Scan(&role, &super, &bypass); err != nil {
		return fmt.Errorf("db: check role: %w", err)
	}
	if !super && !bypass {
		return nil
	}
	if os.Getenv(EnvAllowRLSBypass) == "1" {
		return nil
	}
	return fmt.Errorf("%w: role %q (superuser %t, bypassrls %t); connect as a plain role or set %s=1 for local development",
		ErrRLSBypass, role, super, bypass, EnvAllowRLSBypass)
}
