package discord

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/disgoorg/disgo/gateway"
)

var _ gateway.IdentifyRateLimiter = (*IdentifyRateLimiter)(nil)

// ErrIdentifyLimiterStopped is returned when Wait is interrupted by shutdown.
var ErrIdentifyLimiterStopped = errors.New("identify rate limiter stopped")

// IdentifyRateLimiter guards Discord's 1,000 Identify/24h budget locally by
// enforcing a minimum spacing and a rolling 24-hour cap while immediately
// waking any blocked Wait call on Close.
type IdentifyRateLimiter struct {
	minInterval time.Duration
	maxPer24h   int
	now         func() time.Time

	mu     sync.Mutex
	stamps []time.Time
	stopCh chan struct{}
	closed bool
}

// NewIdentifyRateLimiter constructs a shutdown-aware IdentifyRateLimiter.
func NewIdentifyRateLimiter(minInterval time.Duration, maxPer24h int, now func() time.Time) *IdentifyRateLimiter {
	if now == nil {
		now = time.Now
	}
	return &IdentifyRateLimiter{
		minInterval: minInterval,
		maxPer24h:   maxPer24h,
		now:         now,
		stopCh:      make(chan struct{}),
	}
}

// Close immediately unblocks any goroutine waiting inside Wait and rejects
// subsequent Wait calls so Gateway.Close cannot stall on reconnect backoff.
func (l *IdentifyRateLimiter) Close(_ context.Context) {
	l.mu.Lock()
	if !l.closed {
		l.closed = true
		close(l.stopCh)
	}
	l.mu.Unlock()
}

// Wait blocks until an Identify is permitted within minInterval and maxPer24h,
// or returns early when ctx is cancelled or Close is called.
func (l *IdentifyRateLimiter) Wait(ctx context.Context, _ int) error {
	for {
		delay, stopped := l.nextDelay()
		if stopped {
			return ErrIdentifyLimiterStopped
		}
		if delay <= 0 {
			return nil
		}

		timer := time.NewTimer(delay)
		select {
		case <-l.stopCh:
			timer.Stop()
			return ErrIdentifyLimiterStopped
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Unlock satisfies gateway.IdentifyRateLimiter.
func (l *IdentifyRateLimiter) Unlock(_ int) {}

func (l *IdentifyRateLimiter) nextDelay() (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.closed {
		return 0, true
	}

	now := l.now()
	cutoff := now.Add(-24 * time.Hour)
	kept := l.stamps[:0]
	for _, ts := range l.stamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	l.stamps = kept

	var wait time.Duration
	if len(l.stamps) > 0 {
		last := l.stamps[len(l.stamps)-1]
		if gap := last.Add(l.minInterval).Sub(now); gap > wait {
			wait = gap
		}
	}
	if len(l.stamps) >= l.maxPer24h {
		oldest := l.stamps[0]
		if windowWait := oldest.Add(24 * time.Hour).Sub(now); windowWait > wait {
			wait = windowWait
		}
	}
	if wait > 0 {
		return wait, false
	}

	l.stamps = append(l.stamps, now)
	return 0, false
}
