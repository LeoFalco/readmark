// Package jobs runs the service's periodic background work.
package jobs

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Job is work run every Interval, first right after the scheduler starts.
type Job struct {
	Name     string
	Interval time.Duration
	Run      func(ctx context.Context) error
}

// Ticker makes the channel that fires every interval; tests replace it to drive the jobs by hand.
type Ticker func(interval time.Duration) (c <-chan time.Time, stop func())

func RealTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

func Run(ctx context.Context, log *slog.Logger, tick Ticker, jobs ...Job) {
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, stop := tick(j.Interval)
			defer stop()
			for {
				runOnce(ctx, log, j)
				select {
				case <-ctx.Done():
					return
				case <-c:
				}
			}
		}()
	}
	wg.Wait()
}

func runOnce(ctx context.Context, log *slog.Logger, j Job) {
	if ctx.Err() != nil {
		return
	}
	start := time.Now()
	if err := j.Run(ctx); err != nil {
		log.Error("job failed", "job", j.Name, "err", err)
		return
	}
	log.Debug("job done", "job", j.Name, "took", time.Since(start))
}

type Deleter interface {
	DeleteOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}

func Retention(d Deleter, retention, interval time.Duration, now func() time.Time, log *slog.Logger) Job {
	return Job{Name: "retention", Interval: interval, Run: func(ctx context.Context) error {
		n, err := d.DeleteOlderThan(ctx, now().Add(-retention))
		if n > 0 {
			log.Info("retention deleted old messages", "messages", n)
		}
		return err
	}}
}
