package sessions_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/LeoFalco/readmark/internal/sessions"
)

func TestLoggerRedactsNumbersAndJIDs(t *testing.T) {
	var buf bytes.Buffer
	log := sessions.NewLogger(slog.New(slog.NewJSONHandler(&buf, nil)), "Client").Sub("Socket")

	log.Infof("Successfully paired %s", "5511987654321.0:7@s.whatsapp.net")
	log.Warnf("message from 123456789012345@lid in 120363000000000001@g.us")
	log.Errorf("failed to send to +55 11 98765-4321 or 5511987654321: code %d", 479)
	log.Debugf("debug with 5511987654321")

	out := buf.String()
	for _, leak := range []string{"5511987654321", "123456789012345", "120363000000000001", "@s.whatsapp.net", "@lid"} {
		if strings.Contains(out, leak) {
			t.Errorf("log leaks %q:\n%s", leak, out)
		}
	}
	for _, kept := range []string{"Successfully paired <jid>", "code 479", `"module":"Client/Socket"`, "@g.us"} {
		if !strings.Contains(out, kept) {
			t.Errorf("log misses %q:\n%s", kept, out)
		}
	}
	if strings.Count(out, "\n") != 3 {
		t.Errorf("want 3 lines (debug dropped):\n%s", out)
	}
}
