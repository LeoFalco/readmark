package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	sentryhttp "github.com/getsentry/sentry-go/http"
	sentryslog "github.com/getsentry/sentry-go/slog"
)

// StartSentry turns on error, trace and log reporting when READMARK_SENTRY_DSN is set. It returns
// the log handler to use from then on (base plus Sentry) and a function to call before the process
// exits, which sends what is still queued. Without a DSN it returns base unchanged.
func StartSentry(cfg Config, base slog.Handler) (slog.Handler, func(), error) {
	if cfg.SentryDSN == "" {
		return base, func() {}, nil
	}
	err := sentry.Init(sentry.ClientOptions{
		Dsn:           cfg.SentryDSN,
		Release:       cfg.Release,
		Environment:   "production",
		EnableTracing: true,
		TracesSampler: func(ctx sentry.SamplingContext) float64 {
			// The container healthcheck and the deploy call these every few seconds.
			if strings.HasSuffix(ctx.Span.Name, "/livez") || strings.HasSuffix(ctx.Span.Name, "/healthz") {
				return 0
			}
			return cfg.SentryTracesSampleRate
		},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("READMARK_SENTRY_DSN: %w", err)
	}
	logs := sentryslog.Option{LogLevel: []slog.Level{slog.LevelWarn, slog.LevelError}}.NewSentryHandler(context.Background())
	return slog.NewMultiHandler(base, logs, errorEvents{}), func() { sentry.Flush(2 * time.Second) }, nil
}

// errorEvents reports each error log as a Sentry issue, named after the log message. Only the
// message and the "err" attribute are sent: other attributes stay in the logs.
type errorEvents struct{}

func (errorEvents) Enabled(_ context.Context, level slog.Level) bool { return level >= slog.LevelError }
func (h errorEvents) WithAttrs([]slog.Attr) slog.Handler             { return h }
func (h errorEvents) WithGroup(string) slog.Handler                  { return h }

func (errorEvents) Handle(ctx context.Context, r slog.Record) error {
	hub := sentry.GetHubFromContext(ctx)
	if hub == nil {
		hub = sentry.CurrentHub()
	}
	var cause error
	r.Attrs(func(a slog.Attr) bool {
		if err, ok := a.Value.Any().(error); ok && a.Key == "err" {
			cause = err
		}
		return cause == nil
	})
	if cause == nil {
		hub.CaptureMessage(r.Message)
	} else {
		hub.CaptureException(fmt.Errorf("%s: %w", r.Message, cause))
	}
	return nil
}

// traced starts a Sentry trace per request and reports panics, which net/http would only log.
// It does nothing until StartSentry ran.
func traced(next http.Handler) http.Handler {
	return sentryhttp.New(sentryhttp.Options{Repanic: true}).Handle(next)
}

// SentryUser names the account on what Sentry records for this request.
func SentryUser(r *http.Request, user sentry.User) {
	if hub := sentry.GetHubFromContext(r.Context()); hub != nil {
		hub.Scope().SetUser(user)
	}
}
