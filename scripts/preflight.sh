#!/usr/bin/env bash
# Checks to run before opening a PR (npm run preflight). Stops at the first error.
# With arguments it runs only the named steps (lint, bridge, server): CI runs each step in its own job.
set -euo pipefail
cd "$(dirname "$0")/.."

lint() {
  echo "== spelling (English only)"
  npm run -s spell

  echo "== markdown"
  npm run -s lint:md
}

bridge() {
  echo "== bridge (Go)"
  (
    cd packages/bridge
    go vet ./...
    go test -race -coverprofile=coverage.out ./...
    go tool cover -func=coverage.out | awk '/^total:/ { sub("%", "", $3); print "coverage " $3 "%"; if ($3 + 0 < 90) { print "bridge coverage below 90%"; exit 1 } }'
    rm coverage.out
    # Pinned version, so a new linter release cannot break the preflight without notice.
    go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
  )
}

server() {
  echo "== MCP server (Python)"
  python3 -m compileall -q -l packages/mcp-server
  (
    cd packages/mcp-server
    uv sync -q
    uvx -q pyright@1.1.414
    uv run -q pytest -q --cov
  )
}

steps=("$@")
[ ${#steps[@]} -eq 0 ] && steps=(lint bridge server)
for step in "${steps[@]}"; do
  case "$step" in
    lint | bridge | server) "$step" ;;
    *) echo "unknown step: $step (use lint, bridge or server)" >&2; exit 2 ;;
  esac
done

echo "== preflight ok"
