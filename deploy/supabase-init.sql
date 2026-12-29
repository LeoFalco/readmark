-- Production database on Supabase. Run once in the project's SQL editor (it runs as `postgres`),
-- after replacing CHANGE_ME with a strong password (letters and digits only keep the URL simple).
--
-- The app connects as readmark_app: LOGIN, not a superuser, no BYPASSRLS, so db.EnsureNoRLSBypass
-- passes and row level security binds it. Supabase's own `postgres` and `service_role` roles have
-- BYPASSRLS; never put them in READMARK_DATABASE_URL.
--
-- Everything Readmark creates (its tables and whatsmeow's device store) goes to the schema
-- `readmark`, not `public`: Supabase's Data API serves `public` to the anon and authenticated roles,
-- and the whatsmeow_* tables have no row level security. readmark_app owns the tables it creates
-- there, which is fine: every tenant table uses FORCE ROW LEVEL SECURITY, which binds the owner too.
CREATE ROLE readmark_app LOGIN PASSWORD 'CHANGE_ME' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE NOREPLICATION;

CREATE SCHEMA IF NOT EXISTS readmark;
GRANT USAGE, CREATE ON SCHEMA readmark TO readmark_app;
-- Unqualified names resolve to `readmark` only; applies to every new connection of the role.
ALTER ROLE readmark_app SET search_path = readmark;

-- Check (expected: readmark_app | f | f).
SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname = 'readmark_app';
