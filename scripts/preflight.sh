#!/usr/bin/env bash
# Checks to run before opening a PR (npm run preflight). Stops at the first error.
set -euo pipefail
cd "$(dirname "$0")/.."

echo "== spelling (English only)"
npm run -s spell

echo "== markdown"
npm run -s lint:md

echo "== bridge (Go)"
(
  cd packages/bridge
  go vet ./...
  go test -coverprofile=coverage.out ./...
  go tool cover -func=coverage.out | awk '/^total:/ { sub("%", "", $3); print "coverage " $3 "%"; if ($3 + 0 < 90) { print "bridge coverage below 90%"; exit 1 } }'
  rm coverage.out
  # Pinned version, so a new linter release cannot break the preflight without notice.
  go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
)

echo "== MCP server (Python)"
python3 -m compileall -q -l packages/mcp-server
(
  cd packages/mcp-server
  uv sync -q
  uvx -q pyright@1.1.414
  uv run -q pytest -q --cov
)

echo "== preflight ok"
