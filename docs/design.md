# Readmark: hosted WhatsApp MCP for hobbyists

Hosted, multi-tenant version of whatsapp-mcp (seeded from the local server in `packages/` at the commit in
`UPSTREAM_COMMIT`, MIT, see `LICENSE`). Each customer pairs one personal WhatsApp
number with a pairing code and connects AI agents (Claude, Codex) to it through a remote MCP server.

The product uses the unofficial WhatsApp Web protocol (whatsmeow). Never put "WhatsApp" in the
product name or logo; show a "not affiliated with WhatsApp or Meta" notice in the panel.

## Scope of the MVP

- Free closed beta: at most `READMARK_MAX_TENANTS` (default 20) paired sessions; later sign-ups go to a
  waitlist. One WhatsApp number per tenant. No billing (Stripe is phase 2).
- Login with GitHub or Google only. No passwords.
- Pairing with `PairPhone` (8 character code typed on the phone) or by QR code shown in the panel.
- Remote MCP at `/mcp` (Streamable HTTP), protected by OAuth 2.1.
- REST API at `/v1/...` with personal API tokens created in the panel.
- Message history kept 7 days (`READMARK_RETENTION`), media never stored (downloaded on demand).
- Voice note transcription (whisper) is out of scope.

## Architecture

One Go binary (`cmd/readmark`) plus Postgres.

| Package | Responsibility |
| --- | --- |
| `internal/db` | pgx pool, embedded SQL migrations, `WithTenant(ctx, tenantID, fn)` that runs `fn` in a transaction with `SET LOCAL app.tenant_id`. |
| `internal/store` | chats, messages, contacts per tenant. Every table has `tenant_id`, RLS enabled and FORCED, policy `tenant_id = current_setting('app.tenant_id')::uuid`. The app connects as a non-owner role in tests to prove isolation. |
| `internal/sessions` | Manager of one whatsmeow client per tenant: start on boot for paired tenants, `Pair(ctx, tenantID, phone) (code, error)` via `PairPhone`, status (`unpaired`, `pairing`, `connected`, `disconnected`, `logged_out`), logout. whatsmeow device store in the same Postgres via `sqlstore`. Depends on an interface so tests use a fake client. |
| `internal/bridge` | WhatsApp actions (send, media, groups, polls, presence, history), tenant scoped. It acts through `sessions.Client` and shares the protocol helpers of `packages/whatsapp` with the local server. |
| `internal/mcp` | the tools of `packages/tools` served over `mcp.StreamableHTTPHandler`; each request carries the tenant and scopes from the access token in its context (`oauth.TenantID`). Send/change tools require scope `wa:send`. |
| `internal/oauth` | OAuth 2.1 authorization server: RFC 9728 protected resource metadata, RFC 8414 server metadata, RFC 7591 dynamic client registration, `/authorize` with PKCE S256 only, `/token` (authorization_code, refresh_token with rotation). Scopes `wa:read`, `wa:send`; consent screen pre-selects read-only. Access token TTL 1h. Tokens stored as SHA-256 hashes. |
| `internal/login` | GitHub and Google login, signed session cookie. |
| `internal/api` | REST `/v1` behind the same bearer middleware as `/mcp` (personal API tokens or OAuth access tokens): `GET /v1/chats`, `GET /v1/chats/{jid}/messages`, `GET /v1/messages/{id}?chat=`, `POST /v1/messages` (send text), `GET /v1/session`. Reads need `wa:read`, sending `wa:send` (403 otherwise). |
| `internal/ratelimit` | in-memory token buckets: per tenant 60 requests/min shared by `/mcp` and `/v1` (HTTP 429 with `Retry-After`), 200 sends/day (every message the bridge sends: text, files, polls, reactions, edits, deletes, forwards; MCP tools answer a failed result naming the limit, REST answers 429), and 10 dynamic client registrations/hour per IP. |
| `internal/jobs` | scheduler for the hourly jobs: retention (`store.DeleteOlderThan(now - READMARK_RETENTION)`), OAuth cleanup and login session cleanup. |
| `internal/web` | server-rendered panel (`html/template`): landing with the not-affiliated and waitlist notices, dashboard (session status polled every 4 s, pairing code, unpair), connected OAuth clients with revoke, API tokens, MCP connection instructions, delete account. |
| `internal/app`, `cmd/readmark` | configuration from the environment and the wiring of everything above; graceful shutdown on SIGTERM. |

The panel's polling uses `internal/web/static/hx.js`, a few lines that implement the `hx-get` /
`hx-trigger="every Ns"` attributes of htmx and always swap the element itself. It is not a drop-in
for htmx: the templates rely on that default.

### Limits and the single instance

The rate limits live in the memory of the process: the MVP runs one instance. With several
instances each would apply its own copy of every limit (and a restart resets them). Moving to
several instances needs a shared store for the buckets (Postgres or Redis).

`wait_for_messages` waits at most 60 s per call (longer `timeout_seconds` are cut) and at most 2
calls run at once per tenant; a third gets a tool error. Each poll of the store is its own short
transaction, so no database connection is held while waiting.

## Data isolation

- Every tenant table (`chats`, `messages`, `contacts`, `polls`, `poll_votes`, `users`) has row level
  security ENABLED and FORCED with the policy `tenant_id = app.tenant_id`. `users` also shows the
  one row whose `provider:provider_user_id` equals `app.login_subject`. Nothing sets that today:
  the login finds accounts in `identities`, which has no row level security. Writes need the tenant.
- At startup the service calls `db.EnsureNoRLSBypass`, which refuses a role that is a superuser or
  has BYPASSRLS. `READMARK_ALLOW_RLS_BYPASS=1` skips it, for local development only.
- The whatsmeow device store (`whatsmeow_*` tables: keys, sessions, address book, LID map of every
  tenant) is keyed by device JID and cannot use the tenant setting, so it has no row level
  security. Only `internal/sessions` touches it, through its own connection (`sqlstore`), which may
  use the owner role. The MCP tools and the REST API never read it directly: the address book they
  show is the copy the event handler writes into `contacts`, and LID lookups go through the
  tenant's own client.
- whatsmeow logs go through `sessions.NewLogger`, which drops debug lines and redacts JIDs and
  digit runs of 8 or more at the other levels.

## Configuration (env)

| Variable | Default | Meaning |
| --- | --- | --- |
| `READMARK_DATABASE_URL` | required | Readmark's Postgres; its role must not bypass row level security |
| `READMARK_DEVICE_DATABASE_URL` | `READMARK_DATABASE_URL` | whatsmeow's device store (may use the owner role) |
| `READMARK_BASE_URL` | required | public URL, e.g. `https://readmark.example`; issuer and `/mcp` resource |
| `READMARK_SESSION_KEY` | required | at least 32 bytes; signs cookies and CSRF tokens |
| `READMARK_GITHUB_CLIENT_ID`, `READMARK_GITHUB_CLIENT_SECRET` | unset | GitHub login (both or neither) |
| `READMARK_GOOGLE_CLIENT_ID`, `READMARK_GOOGLE_CLIENT_SECRET` | unset | Google login (both or neither) |
| `READMARK_MAX_TENANTS` | 20 | paired or pairing sessions; more pairings get the waitlist message |
| `READMARK_MAX_ACCOUNTS` | 200 | accounts login creates (0: no cap); signed-in accounts without a slot are the waitlist |
| `READMARK_RETENTION` | 168h | message history window (at least 1h) |
| `READMARK_ADDR` | `:8080` | listen address |
| `READMARK_RATE_REQUESTS_PER_MINUTE` | 60 | per tenant on `/mcp` and `/v1` (0 disables) |
| `READMARK_RATE_SENDS_PER_DAY` | 200 | per tenant (0 disables) |
| `READMARK_RATE_REGISTERS_PER_HOUR` | 10 | dynamic client registrations per client IP (0 disables) |
| `READMARK_MCP_SESSION_IDLE` | 30m | MCP sessions close after this long without a request (at least 1m) |
| `READMARK_MCP_MAX_SESSIONS` | 20 | live MCP sessions per tenant; opening one more closes the least recently used |
| `READMARK_TRUST_PROXY` | off | `1` takes the client IP from the last `X-Forwarded-For` entry; set it behind Caddy, never when the service is reachable directly |
| `READMARK_SENTRY_DSN` | off | Sentry DSN for Readmark: errors (each error log and panic), traces and warning/error logs |
| `READMARK_SENTRY_WEB_DSN` | off | Sentry DSN for the panel in the browser: errors, traces and session replays; visible in the page |
| `READMARK_SENTRY_TRACES_SAMPLE_RATE` | 1 | share of requests Readmark traces, from 0 to 1 |
| `READMARK_ALLOW_RLS_BYPASS` | off | `1` accepts a superuser or BYPASSRLS role; local development only |

## Data lifecycle

- Retention (hourly): messages older than `READMARK_RETENTION`, polls created before it (with their
  votes), and chats left without messages whose last activity is older. Contacts are kept: they are
  the address book synced from the phone, not conversation history, and the tools need them to name
  people; they go with the account.
- OAuth cleanup (hourly): expired codes, token pairs whose refresh token expired, expired web
  sessions, and clients registered more than 24 h ago with no code or token left.
- Deleting the account (panel, confirmed by typing `delete`) unlinks the device, deletes its keys
  from the device store and deletes the tenant row, which cascades to users, identities, web
  sessions, chats, messages, contacts, polls, OAuth grants and API tokens.
- A restart resets tenants left in `pairing` (their client is gone) to `unpaired`.

## Operations

- GCP e2-micro (us-central1) running Docker Compose: `readmark` + Caddy (automatic TLS). Postgres on
  Supabase (session pooler, schema `readmark`). 1 GB swap.
- GitHub Actions: test, build image, push to GHCR, deploy over SSH (`docker compose pull && up -d`).
- `/healthz` returns 200 when the database answers a ping, 503 otherwise; no auth. The deploy
  workflow checks it after each deploy.
- `/livez` returns 200 while the process serves HTTP, without touching the database; the container
  healthcheck uses it.
- MCP request bodies may be up to 24 MiB, so the 16 MiB files of `send_file` and
  `send_audio_message` fit as base64. Caddy allows 32 MB.
- Uploads (`internal/uploads`): base64 in a tool call passes through the model, which costs
  tokens and can corrupt the file, so a client with a shell sends files out of band.
  `create_upload` reserves an upload and answers its URL, `PUT /uploads/{id}`, and a secret
  for the `Authorization` header (not the URL, which access logs record). The PUT passes the
  file straight to WhatsApp's media servers (`bridge.Service.Upload`) and Readmark keeps only the
  reference WhatsApp answers; `send_file` with `upload_id` sends it once. Reservations and
  references live in memory for 10 minutes (from the reservation, then from the upload), at most
  10 per tenant; a restart drops them and the client reserves again. The PUT is outside the
  OAuth middleware, authenticated by the secret (kept as a SHA-256 hash), and counts in the
  tenant's requests per minute; the send counts in the sends per day.
- Shutdown (SIGTERM): stop accepting connections, cancel every request context and close the MCP
  sessions (ending SSE streams and `wait_for_messages`), wait up to 15 s, stop the jobs and close
  the WhatsApp sessions. Compose gives the container 30 s (`stop_grace_period`).
- Logs with `log/slog` as JSON.

## Known gaps

- OAuth redirect URIs must be https or http on a loopback host; custom schemes (for example
  `cursor://` or `vscode://`) used by some desktop clients are rejected at registration.

## Definition of done

1. `go build ./...`, `go vet ./...` and `go test ./...` pass.
2. A test proves tenant A's token cannot read tenant B's data (RLS, non-owner role).
3. End-to-end OAuth test: 401 without token, DCR, authorize with PKCE, token, `tools/list` works,
   a send tool is denied with only `wa:read`.
4. Pairing calls `PairPhone` and returns the code (fake client).
5. Retention deletes messages older than 7 days; rate limit answers 429 (tests).
6. `docker compose up` starts Readmark + Postgres and `/healthz` answers 200.
7. The deploy workflow passes actionlint.
8. `https://<host>/healthz` answers 200 on the e2-micro.
