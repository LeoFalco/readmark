-- Local development only (compose.dev.yaml). Runs once, as the postgres superuser, when the
-- database volume is created.
--
-- The app connects as hub_app: LOGIN, not a superuser, no BYPASSRLS, so db.EnsureNoRLSBypass
-- passes and row level security applies without HUB_ALLOW_RLS_BYPASS. hub_app owns the hub
-- database, and on Postgres 15+ the public schema belongs to pg_database_owner, so the app can run
-- its migrations and owns the tables it creates. That is fine: every tenant table uses
-- FORCE ROW LEVEL SECURITY, which applies the policies to the table owner too.
CREATE ROLE hub_app LOGIN PASSWORD 'hub_app' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
CREATE DATABASE hub OWNER hub_app;
