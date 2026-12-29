package ratelimit_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LeoFalco/readmark/internal/ratelimit"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestSixtyFirstRequestInAMinuteGets429(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := ratelimit.New(60, time.Minute, c.now)
	h := l.Middleware("requests", func(r *http.Request) (string, bool) { return r.Header.Get("X-Tenant"), true })(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))

	do := func(tenant string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		req.Header.Set("X-Tenant", tenant)
		h.ServeHTTP(rec, req)
		return rec
	}
	for i := 1; i <= 60; i++ {
		if rec := do("a"); rec.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i, rec.Code)
		}
		c.add(10 * time.Millisecond) // a burst: 60 requests in 0.6 s
	}
	rec := do("a")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("61st request: %d", rec.Code)
	}
	ra, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || ra < 1 || ra > 60 {
		t.Fatalf("Retry-After %q", rec.Header().Get("Retry-After"))
	}
	if do("b").Code != http.StatusOK {
		t.Fatal("another tenant is limited too")
	}
	c.add(time.Duration(ra) * time.Second)
	if do("a").Code != http.StatusOK {
		t.Fatal("still limited after Retry-After")
	}
}

func TestTwoHundredFirstSendInADayIsRefused(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := ratelimit.New(200, 24*time.Hour, c.now)
	for i := 1; i <= 200; i++ {
		if err := l.Check("tenant", "sends"); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
		c.add(time.Second)
	}
	err := l.Check("tenant", "sends")
	var le *ratelimit.Error
	if !errors.As(err, &le) {
		t.Fatalf("201st send: %v", err)
	}
	// The message names the limit, so the user knows which one was reached.
	if le.RetryAfter <= 0 || !strings.Contains(err.Error(), "200 sends per day") {
		t.Fatalf("error %+v: %v", le, err)
	}
}

func TestDisabledLimiterAllowsAll(t *testing.T) {
	l := ratelimit.New(0, time.Minute, nil)
	for range 1000 {
		if ok, _ := l.Allow("x"); !ok {
			t.Fatal("disabled limiter refused")
		}
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/register", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
	if got := ratelimit.ClientIP(r, false); got != "10.0.0.1" {
		t.Errorf("untrusted: %s", got)
	}
	if got := ratelimit.ClientIP(r, true); got != "2.2.2.2" {
		t.Errorf("trusted: %s", got)
	}
}
