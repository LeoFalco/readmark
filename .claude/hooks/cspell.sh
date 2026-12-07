#!/usr/bin/env bash
# PostToolUse: roda o cspell no arquivo que o Claude acabou de editar.
# Saída 2 devolve o aviso ao Claude, que corrige o erro ou adiciona o termo em cspell.json.

file=$(jq -r '.tool_response.filePath // .tool_input.file_path // empty')

# Só arquivos do projeto, e só se o cspell estiver instalado (npm install).
case "$file" in
  "$CLAUDE_PROJECT_DIR"/*) ;;
  *) exit 0 ;;
esac
cd "$CLAUDE_PROJECT_DIR" || exit 0
[ -x node_modules/.bin/cspell ] || exit 0

if ! out=$(node_modules/.bin/cspell lint --no-progress --no-summary --no-must-find-files --gitignore "$file" 2>&1); then
  echo "cspell achou palavras desconhecidas: corrija o erro de digitação ou, se for termo do projeto, adicione em cspell.json." >&2
  echo "$out" >&2
  exit 2
fi
