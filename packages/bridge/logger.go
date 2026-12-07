package main

import (
	"fmt"
	"log"
	"os"

	waLog "go.mau.fi/whatsmeow/util/log"
)

// appLog is the log for the bridge code outside main. It starts with stdout only (for tests), and
// main replaces it with the logger that also writes to logs/bridge.log.
var appLog waLog.Logger = dateLogger{module: "Bridge", out: log.New(os.Stdout, "", log.LstdFlags)}

// dateLogger implements waLog.Logger with the full date in each line (waLog.Stdout shows only the time).
type dateLogger struct {
	module string
	out    *log.Logger
}

func (l dateLogger) logf(level, msg string, args ...any) {
	l.out.Printf("[%s %s] %s", l.module, level, fmt.Sprintf(msg, args...))
}

func (l dateLogger) Warnf(msg string, args ...any) { l.logf("WARN", msg, args...) }

func (l dateLogger) Errorf(msg string, args ...any) { l.logf("ERROR", msg, args...) }

func (l dateLogger) Infof(msg string, args ...any) { l.logf("INFO", msg, args...) }

func (l dateLogger) Debugf(msg string, args ...any) {} // whatsmeow debug output would flood the log file

func (l dateLogger) Sub(module string) waLog.Logger {
	return dateLogger{module: l.module + "/" + module, out: l.out}
}
