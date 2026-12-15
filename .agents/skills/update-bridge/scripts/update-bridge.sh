#!/usr/bin/env bash
# Pull main, rebuild the bridge, restart it and wait until it is connected to WhatsApp.
# Exit codes: 0 updated and connected; 1 a step failed (before the build finishes the old bridge keeps
# running); 2 the WhatsApp session is gone and a QR code must be scanned in a terminal.
set -euo pipefail

PORT=8080 # Port in packages/bridgeapi/bridgeapi.go
STOP_TIMEOUT=20
START_TIMEOUT=60

ROOT=$(git -C "$(dirname "$0")" rev-parse --show-toplevel)
BRIDGE="$ROOT/packages/bridge"
cd "$ROOT"

fail() { echo "update-bridge: $*" >&2; exit 1; }

branch=$(git branch --show-current)
[ "$branch" = main ] || fail "checkout is on '$branch', not main"
git diff --quiet HEAD -- || fail "the checkout has uncommitted changes"

old=$(git rev-parse HEAD)
# Fetch into the remote-tracking ref and merge that ref, not FETCH_HEAD: a fetch running at the same
# time (an editor's auto-fetch) can leave several heads in FETCH_HEAD and make git pull refuse.
git fetch --quiet origin +refs/heads/main:refs/remotes/origin/main || fail "git fetch failed"
git merge --quiet --ff-only refs/remotes/origin/main || fail "main cannot fast-forward to origin/main"
new=$(git rev-parse HEAD)

# Build next to the running binary first, so a broken build leaves the bridge untouched.
(cd "$BRIDGE" && go build -o whatsapp-bridge.new .) || fail "go build failed; the running bridge was not touched"
# Running MCP servers keep their old binary until they are reconnected; go build replaces the file, not them.
(cd "$ROOT/packages/mcp" && go build -o whatsapp-mcp-server .) || fail "MCP server build failed; the running bridge was not touched"

pids=$(lsof -nP -t -iTCP:"$PORT" -sTCP:LISTEN 2>/dev/null || true)
for pid in $pids; do
  comm=$(ps -o comm= -p "$pid" || true)
  [ "${comm##*/}" = whatsapp-bridge ] || fail "port $PORT is held by '$comm' (pid $pid), not the bridge"
done
for pid in $pids; do
  kill -TERM "$pid" 2>/dev/null || true
done
for pid in $pids; do
  for _ in $(seq "$STOP_TIMEOUT"); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 1
  done
  if kill -0 "$pid" 2>/dev/null; then
    echo "update-bridge: pid $pid ignored SIGTERM for ${STOP_TIMEOUT}s, sending SIGKILL" >&2
    kill -KILL "$pid" 2>/dev/null || true
  fi
done

mv -f "$BRIDGE/whatsapp-bridge.new" "$BRIDGE/whatsapp-bridge"
mkdir -p "$BRIDGE/logs"
log="$BRIDGE/logs/stdout.log"
offset=$(($( [ -f "$log" ] && wc -c <"$log" || echo 0) + 1))
# The bridge must start from its own folder; nohup and the subshell detach it from this shell.
bridge_pid=$(cd "$BRIDGE" && { nohup ./whatsapp-bridge >>"$log" 2>&1 </dev/null & echo $!; })

connected() { curl -fsS --max-time 2 "http://127.0.0.1:$PORT/api/health" 2>/dev/null | grep -q '"connected":true'; }
# The REST server only starts after login, so a QR code in the log means the session is gone.
for _ in $(seq "$START_TIMEOUT"); do
  sleep 1
  connected && break
  if tail -c +"$offset" "$log" | grep -q "Scan this QR code"; then
    kill -TERM "$bridge_pid" 2>/dev/null || true
    echo "update-bridge: the WhatsApp session is gone; run ./whatsapp-bridge in a terminal in packages/bridge to scan the QR code" >&2
    exit 2
  fi
  if ! kill -0 "$bridge_pid" 2>/dev/null; then
    tail -c +"$offset" "$log" | tail -n 20 >&2
    fail "the new bridge exited during startup"
  fi
done
if ! connected; then
  tail -c +"$offset" "$log" | tail -n 20 >&2
  fail "the bridge did not report connected within ${START_TIMEOUT}s (pid $bridge_pid left running)"
fi

echo "update-bridge: running $(git rev-parse --short HEAD), pid $bridge_pid"
if [ "$old" != "$new" ]; then
  git log --oneline "$old..$new"
  if ! git diff --quiet "$old" "$new" -- packages/mcp; then
    echo "update-bridge: the MCP server changed; reconnect it (/mcp in Claude Code) to load the new tools"
  fi
else
  echo "update-bridge: already up to date; the bridge was rebuilt and restarted anyway"
fi
