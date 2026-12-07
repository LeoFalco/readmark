#!/usr/bin/env bash
# Verificações antes de abrir um PR (npm run preflight). Para no primeiro erro.
set -euo pipefail
cd "$(dirname "$0")/.."

echo "== ortografia"
npm run -s spell

echo "== markdown"
npm run -s lint:md

echo "== ponte (Go)"
(
  cd packages/bridge
  go vet ./...
  go test ./...
  # Versão fixa: uma versão nova do linter não quebra o preflight sem aviso.
  go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
)

echo "== servidor MCP (Python)"
python3 -m compileall -q -l packages/mcp-server
(
  cd packages/mcp-server
  uv sync -q
  uvx -q pyright@1.1.414
)

echo "== preflight ok"
