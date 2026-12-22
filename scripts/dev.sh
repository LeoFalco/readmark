#!/usr/bin/env bash
# Local development: Postgres in Docker (compose.dev.yaml), the hub from source on this machine.
# Optional .env.dev (ignored by git) holds the OAuth client IDs and secrets needed to sign in.
set -euo pipefail
cd "$(dirname "$0")/.."

port="${HUB_DEV_PORT:-8080}"
db_port="${HUB_DEV_DB_PORT:-5433}"

docker compose -f compose.dev.yaml up -d --wait db

set -a
# shellcheck disable=SC1091
[ -f .env.dev ] && . ./.env.dev
HUB_ADDR="127.0.0.1:$port"
HUB_BASE_URL="http://localhost:$port"
HUB_DATABASE_URL="postgres://hub_app:hub_app@127.0.0.1:$db_port/hub?sslmode=disable"
# Development-only key, the same as compose.dev.yaml.
HUB_SESSION_KEY="${HUB_SESSION_KEY:-0000000000000000000000000000000000000000000000000000000000000000}"
set +a

exec go run ./cmd/hub
