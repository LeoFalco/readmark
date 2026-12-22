// Package ratelimit keeps per-key token buckets in memory.
//
// The buckets live in the process, so the limits assume a single instance of the service (the
// MVP runs one). With several instances each would enforce its own copy of every limit.
package ratelimit

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limiter is a set of token buckets, one per key, each holding up to Limit tokens and refilling
// Limit tokens per Period (evenly). A zero or negative Limit disables the limiter.
type Limiter struct {
	limit  float64
	period time.Duration
	now    func() time.Time

	mu      sync.Mutex
	buckets map[string]*bucket
	calls   int
}

type bucket struct {
	tokens float64
	at     time.Time
}

func New(limit int, period time.Duration, now func() time.Time) *Limiter {
	return &Limiter{limit: float64(limit), period: period, now: now, buckets: map[string]*bucket{}}
}

// pruneEvery is how many calls pass between sweeps of the buckets that are full again.
const pruneEvery = 1000

func (l *Limiter) Allow(key string) (bool, time.Duration) {
	if l.limit <= 0 || l.period <= 0 {
		return true, 0
	}
	now := l.now()
	rate := l.limit / float64(l.period) // tokens per nanosecond

	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	if l.calls%pruneEvery == 0 {
		l.prune(now, rate)
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.limit, at: now}
		l.buckets[key] = b
	}
	if elapsed := now.Sub(b.at); elapsed > 0 {
		b.tokens = math.Min(l.limit, b.tokens+float64(elapsed)*rate)
	}
	b.at = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	wait := time.Duration(math.Ceil((1 - b.tokens) / rate))
	return false, wait
}

// prune drops the buckets that have refilled completely: they behave like new ones.
func (l *Limiter) prune(now time.Time, rate float64) {
	for k, b := range l.buckets {
		if b.tokens+float64(now.Sub(b.at))*rate >= l.limit {
			delete(l.buckets, k)
		}
	}
}

// Error is a refusal by a limit. It names the limit, so the caller can tell the user which one.
type Error struct {
	// What is the limited thing, plural ("requests", "sends").
	What       string
	Limit      int
	Period     time.Duration
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	return fmt.Sprintf("rate limit reached: at most %d %s per %s; try again in %s",
		e.Limit, e.What, periodName(e.Period), e.RetryAfter.Round(time.Second))
}

func (e *Error) RetryAfterSeconds() string {
	return strconv.Itoa(max(1, int(math.Ceil(e.RetryAfter.Seconds()))))
}

func periodName(d time.Duration) string {
	switch d {
	case time.Minute:
		return "minute"
	case time.Hour:
		return "hour"
	case 24 * time.Hour:
		return "day"
	}
	return d.String()
}

func (l *Limiter) Check(key, what string) error {
	if e := l.refusal(key, what); e != nil {
		return e
	}
	return nil
}

func (l *Limiter) refusal(key, what string) *Error {
	ok, wait := l.Allow(key)
	if ok {
		return nil
	}
	return &Error{What: what, Limit: int(l.limit), Period: l.period, RetryAfter: wait}
}

func WriteHTTP(w http.ResponseWriter, e *Error) {
	w.Header().Set("Retry-After", e.RetryAfterSeconds())
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusTooManyRequests)
	json.NewEncoder(w).Encode(map[string]string{"error": "rate_limited", "message": e.Error()})
}

func (l *Limiter) Middleware(what string, keyOf func(*http.Request) (string, bool)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if key, ok := keyOf(r); ok {
				if e := l.refusal(key, what); e != nil {
					WriteHTTP(w, e)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ClientIP returns the IP of the client of r. With trustProxy, it is the last address of
// X-Forwarded-For (the one the reverse proxy in front of the service appended); otherwise the
// connection's remote address.
func ClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
