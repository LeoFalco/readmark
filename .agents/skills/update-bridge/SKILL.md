---
name: update-bridge
description: Update the local WhatsApp bridge to the latest main - pull, rebuild, restart and wait until it is connected - with one script. Use after pull requests are merged into main, when main has new commits, when the user asks to update, rebuild or restart the bridge, or when a tool fails because the bridge runs an old build (missing endpoint, missing column, empty list_messages after a schema change).
---

# Update the bridge

Run the script and act on its exit code. Do not run the steps by hand: the script does them in a fixed order and stops at the first failure.

```bash
.agents/skills/update-bridge/scripts/update-bridge.sh
```

What it does, in order:

1. Refuses to run unless the main checkout is on `main` with no uncommitted changes.
2. Fetches `origin/main` and fast-forwards `main` to it.
3. Builds `packages/bridge/whatsapp-bridge.new` and the MCP server binary `packages/mcp-server/whatsapp-mcp-server`. If either build fails, the running bridge is left alone.
4. Stops the process listening on port 8080 with SIGTERM (SIGKILL after 20 s). It refuses if that process is not the bridge.
5. Replaces the binary and starts it from `packages/bridge` in the background, with output appended to `packages/bridge/logs/stdout.log`.
6. Waits up to 60 s for `GET /api/health` to report `"connected":true`.

## Exit codes

- **0**: the new build is running and connected. If the output says the MCP server changed, tell the user to reconnect it with `/mcp` so the new tools load; you cannot do that for them.
- **1**: a step failed; the message says which. Report it. Before step 4 the old bridge is still running. Fix the cause (for example commit or stash changes, or switch the checkout to `main` after asking the user) and run the script again.
- **2**: the WhatsApp session is gone and a QR code must be scanned. The script stopped the new bridge. Ask the user to run `./whatsapp-bridge` in a terminal inside `packages/bridge` and scan the code; do not try to show the QR code yourself.
