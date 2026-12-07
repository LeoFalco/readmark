#!/usr/bin/env bash
# PostToolUse: runs cspell on the file Claude just edited.
# Exit code 2 sends the warning back to Claude, which fixes the typo or adds the term to cspell.json.

file=$(jq -r '.tool_response.filePath // .tool_input.file_path // empty')

# Only project files, and only if cspell is installed (npm install).
case "$file" in
  "$CLAUDE_PROJECT_DIR"/*) ;;
  *) exit 0 ;;
esac
cd "$CLAUDE_PROJECT_DIR" || exit 0
[ -x node_modules/.bin/cspell ] || exit 0

if ! out=$(node_modules/.bin/cspell lint --no-progress --no-summary --no-must-find-files --gitignore "$file" 2>&1); then
  echo "cspell found unknown words: fix the typo or, if it is a project term, add it to cspell.json. Code, comments, commits and PRs are in English." >&2
  echo "$out" >&2
  exit 2
fi
