# readmark

Monorepo with one Go module and two programs that share code:

- Readmark, the hosted, multi-tenant server: `cmd/readmark`, `internal/`, `deploy/`. Read `docs/design.md` first.
- the local WhatsApp MCP server, for one account: `packages/bridge`, `packages/mcp` and their contract
  `packages/bridgeapi`. Read `docs/local-server.md` first.

Both use two libraries: `packages/whatsapp` (WhatsApp protocol helpers and actions) and
`packages/tools` (what the MCP tools look like: names, descriptions, arguments, results). Follow
`CONTRIBUTING.md`. Rules:

- Everything in the repository is in English: code, identifiers, comments, commit messages.
- Go module `github.com/LeoFalco/readmark`.
- Run `npm run preflight` before pushing and check its exit status. It fails on non-English words. It
  does not run Readmark's tests: run `go test ./cmd/... ./internal/...` too.
- `internal/bridge` and `internal/mcp` started as copies of `packages/bridge` and `packages/mcp`
  (see `UPSTREAM_COMMIT`). What is left in them depends on Postgres and tenants; do not bring back
  SQLite or single-account globals.
- Code that does not depend on storage or tenants goes in `packages/whatsapp` or `packages/tools`
  and is imported by both programs, never copied. Where the two programs behave differently on
  purpose (presence times, poll votes, media file names), each keeps its own code.
- Integration tests need Postgres: `scripts/test-db.sh` starts one in Docker and prints the
  `READMARK_TEST_DATABASE_URL` to export. Tests that need it fail (not skip) when CI sets `CI=true`
  and the variable is missing.
- Never log message content, phone numbers or tokens.
- Commit messages: plain words, no arrows or check marks.
