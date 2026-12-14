// WhatsApp MCP server over stdio, and the `watch` command that prints new incoming messages as JSON lines.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	watch := len(args) > 0 && args[0] == "watch"
	if watch {
		args = args[1:]
	}
	exeDir := executableDir()
	fs := flag.NewFlagSet("whatsapp-mcp-server", flag.ContinueOnError)
	bridge := fs.String("bridge-dir", filepath.Join(exeDir, "..", "bridge"), "folder of the WhatsApp bridge (with its store/)")
	var chats stringList
	interval := 1.0
	if watch {
		fs.Var(&chats, "chat", "chat JID to watch; repeat for several, omit for all chats")
		fs.Float64Var(&interval, "interval", 1.0, "seconds between database polls")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	setPaths(exeDir, filepath.Clean(*bridge))

	if watch {
		var chatJIDs []string // nil follows all chats
		if len(chats) > 0 {
			chatJIDs = chats
		}
		return runWatch(ctx, chatJIDs, time.Duration(interval*float64(time.Second)), stdout)
	}
	transport := &channelTransport{Transport: &mcp.StdioTransport{}}
	watcher := &channelWatcher{send: transport.notify, interval: time.Second}
	defer watcher.unwatch()
	return newServer(watcher).Run(ctx, transport)
}

// runWatch prints one JSON line per new incoming message until the context ends.
func runWatch(ctx context.Context, chatJIDs []string, interval time.Duration, out io.Writer) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	cursor := startCursor()
	for {
		found, next, err := fetchNewMessages(chatJIDs, cursor)
		if err != nil {
			// stdout carries only messages; a failed poll is retried on the next one.
			fmt.Fprintf(os.Stderr, "Watch error: %v\n", err)
		}
		cursor = next
		for _, m := range found {
			if err := enc.Encode(m); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}
