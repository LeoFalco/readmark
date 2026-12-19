# hub

Read `docs/design.md` first. Rules:

- Everything in the repository is in English: code, identifiers, comments, commit messages.
- Go module `github.com/LeoFalco/hub`. Code under `internal/`, entry point `cmd/hub`.
- `internal/bridge`, `internal/mcp` and `internal/bridgeapi` started as copies of upstream
  whatsapp-mcp (see `UPSTREAM_COMMIT`). Adapt them; do not keep SQLite or single-account globals.
- Those copies are being replaced by the library `github.com/LeoFalco/whatsapp-mcp/packages/whatsapp`.
  Code that does not depend on storage or tenants goes there and is imported here, never copied.
- Integration tests need Postgres: `scripts/test-db.sh` starts one in Docker and prints the
  `HUB_TEST_DATABASE_URL` to export. Tests that need it fail (not skip) when CI sets `CI=true`
  and the variable is missing.
- Never log message content, phone numbers or tokens.
- Commit messages: plain words, no arrows or check marks.
