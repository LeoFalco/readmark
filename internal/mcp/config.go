//go:build upstream

// Server paths and options: where the bridge database and token live, and read-only mode.
package mcp

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/LeoFalco/hub/internal/bridgeapi"
)

var (
	serverDir      string
	bridgeDir      string
	messagesDBPath string
	sessionDBPath  string
	tokenPath      string

	bridgeURL = "http://" + bridgeapi.Addr

	// Guards against an incoming message tricking the agent into sending something.
	readOnly = os.Getenv("WHATSAPP_MCP_READ_ONLY") == "1"
)

const readOnlyMsg = "WhatsApp MCP is in read-only mode (WHATSAPP_MCP_READ_ONLY=1): nothing was sent."

// executableDir is the folder of the running binary, which lives next to packages/bridge.
func executableDir() string {
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

func setPaths(server, bridge string) {
	serverDir = server
	bridgeDir = bridge
	messagesDBPath = filepath.Join(bridge, bridgeapi.MessagesDB)
	sessionDBPath = filepath.Join(bridge, bridgeapi.SessionDB)
	tokenPath = filepath.Join(bridge, bridgeapi.TokenFile)
}

func bridgeStart() string {
	return fmt.Sprintf("cd %s && ./whatsapp-bridge", bridgeDir)
}

func bridgeDown() string {
	return fmt.Sprintf("WhatsApp bridge is down (%s). Start it with `%s`.", bridgeapi.Addr, bridgeStart())
}
