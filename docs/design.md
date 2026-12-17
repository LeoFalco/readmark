# hub: hosted WhatsApp MCP for hobbyists (codename)

Hosted, multi-tenant version of whatsapp-mcp (seeded from LeoFalco/whatsapp-mcp at the commit in
`UPSTREAM_COMMIT`, MIT, see `LICENSE.whatsapp-mcp`). Each customer pairs one personal WhatsApp
number with a pairing code and connects AI agents (Claude, Codex) to it through a remote MCP server.

The product uses the unofficial WhatsApp Web protocol (whatsmeow). Never put "WhatsApp" in the
product name or logo; show a "not affiliated with WhatsApp or Meta" notice in the panel.

## Scope of the MVP

- Free closed beta: at most `HUB_MAX_TENANTS` (default 20) paired sessions; later sign-ups go to a
  waitlist. One WhatsApp number per tenant. No billing (Stripe is phase 2).
- Login with GitHub or Google only. No passwords.
- Pairing with `PairPhone` (8 character code typed on the phone). No QR.
- Remote MCP at `/mcp` (Streamable HTTP), protected by OAuth 2.1.
- REST API at `/v1/...` with personal API tokens created in the panel.
- Message history kept 7 days (`HUB_RETENTION`), media never stored (downloaded on demand).
- Voice note transcription (whisper) is out of scope.

## Architecture

One Go binary (`cmd/hub`) plus Postgres.

| Package | Responsibility |
| --- | --- |
| `internal/db` | pgx pool, embedded SQL migrations, `WithTenant(ctx, tenantID, fn)` that runs `fn` in a transaction with `SET LOCAL app.tenant_id`. |
| `internal/store` | chats, messages, contacts per tenant. Every table has `tenant_id`, RLS enabled and FORCED, policy `tenant_id = current_setting('app.tenant_id')::uuid`. The app connects as a non-owner role in tests to prove isolation. |
| `internal/sessions` | Manager of one whatsmeow client per tenant: start on boot for paired tenants, `Pair(ctx, tenantID, phone) (code, error)` via `PairPhone`, status (`unpaired`, `pairing`, `connected`, `disconnected`, `logged_out`), logout. whatsmeow device store in the same Postgres via `sqlstore`. Depends on an interface so tests use a fake client. |
| `internal/bridge` | WhatsApp actions (send, media, groups, polls, presence, history), ported from upstream, tenant scoped. |
| `internal/mcp` | the upstream tools served over `mcp.StreamableHTTPHandler`; each request carries the tenant and scopes from the access token in its context. Send/change tools require scope `wa:send`. |
| `internal/oauth` | OAuth 2.1 authorization server: RFC 9728 protected resource metadata, RFC 8414 server metadata, RFC 7591 dynamic client registration, `/authorize` with PKCE S256 only, `/token` (authorization_code, refresh_token with rotation). Scopes `wa:read`, `wa:send`; consent screen pre-selects read-only. Access token TTL 1h. Tokens stored as SHA-256 hashes. |
| `internal/login` | GitHub and Google login, signed session cookie. |
| `internal/api` | REST `/v1` with personal API tokens (hashed). |
| `internal/ratelimit` | per tenant: 60 requests/min on `/mcp` and `/v1`, 200 sends/day. Over the limit: HTTP 429 (MCP: tool error naming the limit). |
| `internal/retention` | hourly job deleting messages older than the retention window. |
| `internal/web` | server-rendered panel (`html/template` + htmx): login, pair number, session status (SSE), connected OAuth clients with revoke, API tokens, delete account. |

## Data isolation

- Every tenant table (`chats`, `messages`, `contacts`, `polls`, `poll_votes`, `users`) has row level
  security ENABLED and FORCED with the policy `tenant_id = app.tenant_id`. `users` also shows the
  one row whose `provider:provider_user_id` equals `app.login_subject`, which the login sets for a
  single transaction to find the tenant of the identity it authenticates; writes need the tenant.
- At startup the service calls `db.EnsureNoRLSBypass`, which refuses a role that is a superuser or
  has BYPASSRLS. `HUB_ALLOW_RLS_BYPASS=1` skips it, for local development only.
- The whatsmeow device store (`whatsmeow_*` tables: keys, sessions, address book, LID map of every
  tenant) is keyed by device JID and cannot use the tenant setting, so it has no row level
  security. Only `internal/sessions` touches it, through its own connection (`sqlstore`), which may
  use the owner role. The MCP tools and the REST API never read it directly: the address book they
  show is the copy the event handler writes into `contacts`, and LID lookups go through the
  tenant's own client.
- whatsmeow logs go through `sessions.NewLogger`, which drops debug lines and redacts JIDs and
  digit runs of 8 or more at the other levels.

## Configuration (env)

`HUB_DATABASE_URL`, `HUB_BASE_URL`, `HUB_SESSION_KEY`, `HUB_GITHUB_CLIENT_ID`,
`HUB_GITHUB_CLIENT_SECRET`, `HUB_GOOGLE_CLIENT_ID`, `HUB_GOOGLE_CLIENT_SECRET`,
`HUB_MAX_TENANTS` (20), `HUB_RETENTION` (168h), `HUB_ADDR` (:8080).

## Operations

- GCP e2-micro (us-central1) running Docker Compose: `hub` + Caddy (automatic TLS). Postgres on
  Neon. 1 GB swap.
- GitHub Actions: test, build image, push to GHCR, deploy over SSH (`docker compose pull && up -d`).
- `/healthz` returns 200 when the database answers.
- Logs with `log/slog` as JSON.

## Definition of done

1. `go build ./...`, `go vet ./...` and `go test ./...` pass.
2. A test proves tenant A's token cannot read tenant B's data (RLS, non-owner role).
3. End-to-end OAuth test: 401 without token, DCR, authorize with PKCE, token, `tools/list` works,
   a send tool is denied with only `wa:read`.
4. Pairing calls `PairPhone` and returns the code (fake client).
5. Retention deletes messages older than 7 days; rate limit answers 429 (tests).
6. `docker compose up` starts hub + Postgres and `/healthz` answers 200.
7. The deploy workflow passes actionlint.
8. `https://<host>/healthz` answers 200 on the e2-micro.
