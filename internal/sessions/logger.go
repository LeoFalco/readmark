package sessions

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"

	waLog "go.mau.fi/whatsmeow/util/log"
)

// NewLogger returns a waLog.Logger for whatsmeow that writes to l with the given module name.
// Debug output is dropped, since whatsmeow's debug lines carry message details, and the other
// levels go through Redact, so no phone number or JID reaches the log.
func NewLogger(l *slog.Logger, module string) waLog.Logger {
	return slogLogger{module: module, log: l}
}

type slogLogger struct {
	module string
	log    *slog.Logger
}

var (
	jidPattern    = regexp.MustCompile(`[\w.:\-]+@(?:s\.whatsapp\.net|lid)\b`)
	digitsPattern = regexp.MustCompile(`\d{8,}`)
)

// Redact replaces user JIDs (anything@s.whatsapp.net or @lid) and runs of 8 or more digits, which
// may be phone numbers or LIDs, with placeholders.
func Redact(s string) string {
	s = jidPattern.ReplaceAllString(s, "<jid>")
	return digitsPattern.ReplaceAllString(s, "<number>")
}

func (l slogLogger) logf(level slog.Level, msg string, args ...any) {
	ctx := context.Background()
	if !l.log.Enabled(ctx, level) {
		return
	}
	l.log.Log(ctx, level, Redact(fmt.Sprintf(msg, args...)), "module", l.module)
}

func (l slogLogger) Warnf(msg string, args ...any)  { l.logf(slog.LevelWarn, msg, args...) }
func (l slogLogger) Errorf(msg string, args ...any) { l.logf(slog.LevelError, msg, args...) }
func (l slogLogger) Infof(msg string, args ...any)  { l.logf(slog.LevelInfo, msg, args...) }
func (l slogLogger) Debugf(string, ...any)          {}

func (l slogLogger) Sub(module string) waLog.Logger {
	return slogLogger{module: l.module + "/" + module, log: l.log}
}
