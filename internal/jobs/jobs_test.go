package jobs_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/db/dbtest"
	"github.com/LeoFalco/readmark/internal/jobs"
	"github.com/LeoFalco/readmark/internal/store"
	"github.com/google/uuid"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// manualTicker fires only when the test sends on it.
type manualTicker struct {
	c        chan time.Time
	interval atomic.Int64
}

func (m *manualTicker) tick(d time.Duration) (<-chan time.Time, func()) {
	m.interval.Store(int64(d))
	return m.c, func() {}
}

func TestRetentionJobDeletesOldMessages(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	ctx := context.Background()
	st := store.New(d.App)
	var tenant uuid.UUID
	if err := d.Admin.QueryRow(ctx, "INSERT INTO tenants DEFAULT VALUES RETURNING id").Scan(&tenant); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	const chat = "1@s.whatsapp.net"
	for i, ts := range []time.Time{base.Add(-8 * 24 * time.Hour), base.Add(-6 * 24 * time.Hour), base} {
		if err := st.StoreMessage(ctx, tenant, store.Message{ID: string(rune('a' + i)), ChatJID: chat, Content: "x", Timestamp: ts}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		var n int
		d.Admin.QueryRow(ctx, "SELECT count(*) FROM messages").Scan(&n)
		return n
	}

	var clock atomic.Int64
	clock.Store(base.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	ticker := &manualTicker{c: make(chan time.Time)}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		jobs.Run(runCtx, slog.New(slog.DiscardHandler), ticker.tick,
			jobs.Retention(st, 7*24*time.Hour, time.Hour, now, slog.New(slog.DiscardHandler)))
		close(done)
	}()

	waitFor(t, "first run", func() bool { return count() == 2 })
	if got := time.Duration(ticker.interval.Load()); got != time.Hour {
		t.Fatalf("interval %s", got)
	}
	// Two days later, the second message is past the window too.
	clock.Store(base.Add(2 * 24 * time.Hour).UnixNano())
	ticker.c <- time.Now()
	waitFor(t, "second run", func() bool { return count() == 1 })

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestFailingJobRunsAgain(t *testing.T) {
	var runs atomic.Int32
	ticker := &manualTicker{c: make(chan time.Time)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		jobs.Run(ctx, slog.New(slog.DiscardHandler), ticker.tick, jobs.Job{Name: "x", Interval: time.Minute,
			Run: func(context.Context) error { runs.Add(1); return errors.New("boom") }})
		close(done)
	}()
	ticker.c <- time.Now()
	ticker.c <- time.Now()
	waitFor(t, "three runs", func() bool { return runs.Load() >= 3 })
	cancel()
	<-done
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
