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

# go_checks <dir>: vet, tests with the race detector and at least 90% coverage, staticcheck.
# The contract package both programs import has no tests of its own, so the other packages' checks cover it.
go_checks() {
  (
    cd "$1"
    go vet ./... ../bridgeapi
    go test -race -coverprofile=coverage.out ./...
    go tool cover -func=coverage.out | awk -v pkg="$1" '/^total:/ { sub("%", "", $3); print "coverage " $3 "%"; if ($3 + 0 < 90) { print pkg " coverage below 90%"; exit 1 } }'
    rm coverage.out
    # Pinned version, so a new linter release cannot break the preflight without notice.
    go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./... ../bridgeapi
  )
}

bridge() {
  echo "== shared library"
  go_checks packages/whatsapp

  echo "== bridge"
  go_checks packages/bridge
}

server() {
  echo "== MCP server"
  go_checks packages/mcp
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
