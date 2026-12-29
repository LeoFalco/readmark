package app

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
)

func TestSentryGetsErrorLogsAndPanics(t *testing.T) {
	sent := &sentry.MockTransport{}
	if err := sentry.Init(sentry.ClientOptions{Dsn: "https://key@o1.ingest.sentry.io/1", Transport: sent}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sentry.Init(sentry.ClientOptions{}) })

	log := slog.New(errorEvents{})
	log.Info("sessions started")
	log.Warn("slow query")
	if n := len(sent.Events()); n != 0 {
		t.Fatalf("%d events for logs below error", n)
	}
	log.Error("web: render", "page", "dashboard", "err", errors.New("boom"))
	log.Error("readmark stopped")
	events := sent.Events()
	if len(events) != 2 || len(events[0].Exception) == 0 || events[1].Message != "readmark stopped" {
		t.Fatalf("events for two error logs: %+v", events)
	}
	if got := events[0].Exception[len(events[0].Exception)-1].Value; got != "web: render: boom" {
		t.Errorf("error named %q", got)
	}

	// A panic in a handler is reported with the account the request named.
	h := traced(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		SentryUser(r, sentry.User{ID: "tenant-1"})
		panic("broken handler")
	}))
	func() {
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/dashboard", nil))
	}()
	events = sent.Events()
	last := events[len(events)-1]
	if len(events) != 3 || last.User.ID != "tenant-1" || !strings.Contains(last.Message, "broken handler") {
		t.Fatalf("%d events, the last one: user %q, message %q, %d exceptions", len(events), last.User.ID, last.Message, len(last.Exception))
	}
}
