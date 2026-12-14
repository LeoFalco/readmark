// Server paths and options: where the bridge database and token live, and read-only mode.
package main

import (
	"fmt"
	"os"
	"path/filepath"
)

var (
	serverDir      string
	bridgeDir      string
	messagesDBPath string
	sessionDBPath  string
	tokenPath      string

	bridgeAPIBaseURL = "http://" + bridgeAddr + "/api"

	// Guards against an incoming message tricking the agent into sending something.
	readOnly = os.Getenv("WHATSAPP_MCP_READ_ONLY") == "1"
)

// bridgePort is where the bridge serves its REST API (the port in its main.go).
const (
	bridgePort = "8080"
	bridgeAddr = "localhost:" + bridgePort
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
	store := filepath.Join(bridge, "store")
	messagesDBPath = filepath.Join(store, "messages.db")
	sessionDBPath = filepath.Join(store, "whatsapp.db")
	tokenPath = filepath.Join(store, "api_token")
}

func bridgeStart() string {
	return fmt.Sprintf("cd %s && ./whatsapp-bridge", bridgeDir)
}

func bridgeDown() string {
	return fmt.Sprintf("WhatsApp bridge is down (%s). Start it with `%s`.", bridgeAddr, bridgeStart())
}
