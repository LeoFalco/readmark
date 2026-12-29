-- Local development only (compose.dev.yaml). Runs once, as the postgres superuser, when the
-- database volume is created.
--
-- The app connects as readmark_app: LOGIN, not a superuser, no BYPASSRLS, so db.EnsureNoRLSBypass
-- passes and row level security applies without READMARK_ALLOW_RLS_BYPASS. readmark_app owns the
-- readmark database, and on Postgres 15+ the public schema belongs to pg_database_owner, so the app
-- can run its migrations and owns the tables it creates. That is fine: every tenant table uses
-- FORCE ROW LEVEL SECURITY, which applies the policies to the table owner too.
CREATE ROLE readmark_app LOGIN PASSWORD 'readmark_app' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
CREATE DATABASE readmark OWNER readmark_app;
