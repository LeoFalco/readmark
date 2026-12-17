// Package bridge holds the WhatsApp actions of a tenant's session. Most of it is still the upstream
// single-account code behind the "upstream" build tag while it is ported.
package bridge

import (
	"context"
	"fmt"
	"log/slog"

	waLog "go.mau.fi/whatsmeow/util/log"
)

// appLog is the log for the bridge code. It is replaced by the caller with NewLogger.
var appLog waLog.Logger = NewLogger(slog.Default(), "Bridge")

// SetLogger replaces the bridge's own log.
func SetLogger(l waLog.Logger) { appLog = l }

// slogLogger implements waLog.Logger on top of log/slog, so whatsmeow logs as JSON with the rest of
// the service. Debug output is dropped: whatsmeow's debug lines include message details and JIDs.
type slogLogger struct {
	module string
	log    *slog.Logger
}

// NewLogger returns a waLog.Logger that writes to l with the given module name.
func NewLogger(l *slog.Logger, module string) waLog.Logger {
	return slogLogger{module: module, log: l}
}

func (l slogLogger) logf(level slog.Level, msg string, args ...any) {
	ctx := context.Background()
	if !l.log.Enabled(ctx, level) {
		return
	}
	l.log.Log(ctx, level, fmt.Sprintf(msg, args...), "module", l.module)
}

func (l slogLogger) Warnf(msg string, args ...any) { l.logf(slog.LevelWarn, msg, args...) }

func (l slogLogger) Errorf(msg string, args ...any) { l.logf(slog.LevelError, msg, args...) }

func (l slogLogger) Infof(msg string, args ...any) { l.logf(slog.LevelInfo, msg, args...) }

func (l slogLogger) Debugf(msg string, args ...any) {}

func (l slogLogger) Sub(module string) waLog.Logger {
	return slogLogger{module: l.module + "/" + module, log: l.log}
}
