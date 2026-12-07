package main

import (
	"fmt"
	"log"

	waLog "go.mau.fi/whatsmeow/util/log"
)

// dateLogger implementa o waLog.Logger com data no log (o waLog.Stdout só mostra a hora).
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

func (l dateLogger) Debugf(msg string, args ...any) {} // mesmo nível INFO de antes

func (l dateLogger) Sub(module string) waLog.Logger {
	return dateLogger{module: l.module + "/" + module, out: l.out}
}
