package discord

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// TestIdentifyRateLimiterSpacesAndCapsIdentifies proves, in fake time, that
// a caller's successive Waits are each granted at the earliest instant the
// model allows: no sooner than minInterval after the previous grant, and no
// sooner than 24 hours after the grant maxPer24h places earlier.
func TestIdentifyRateLimiterSpacesAndCapsIdentifies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		minInterval time.Duration
		maxPer24h   int
	}{
		{0, 1},
		{0, 3},
		{2 * time.Minute, 1},
		{2 * time.Minute, 3},
		{5 * time.Hour, 4},
		{25 * time.Hour, 2},
	} {
		t.Run(fmt.Sprintf("every %v, %d a day", tc.minInterval, tc.maxPer24h), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				limiter := NewIdentifyRateLimiter(tc.minInterval, tc.maxPer24h, time.Now)
				var grants []time.Duration // Offsets from start.
				for i := range 3*tc.maxPer24h + 2 {
					var want time.Duration
					if i > 0 {
						want = grants[i-1] + tc.minInterval
					}
					if i >= tc.maxPer24h {
						want = max(want, grants[i-tc.maxPer24h]+24*time.Hour)
					}
					if err := limiter.Wait(t.Context(), 0); err != nil {
						t.Fatalf("Wait %d: %v", i, err)
					}
					got := time.Since(start)
					if got != want {
						t.Fatalf("Wait %d granted at +%v, want +%v (earlier grants %v)", i, got, want, grants)
					}
					grants = append(grants, got)
				}
			})
		})
	}
}

// TestIdentifyRateLimiterUnblocksOnClose checks that Close releases a Wait
// blocked on the spacing at once, without any time passing, and that every
// later Wait fails.
func TestIdentifyRateLimiterUnblocksOnClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		limiter := NewIdentifyRateLimiter(2*time.Minute, 500, time.Now)
		if err := limiter.Wait(t.Context(), 0); err != nil {
			t.Fatalf("first Wait failed: %v", err)
		}

		errCh := make(chan error, 1)
		go func() { errCh <- limiter.Wait(t.Context(), 0) }()
		synctest.Wait() // The second Wait is now blocked on the two-minute spacing.

		closedAt := time.Now()
		limiter.Close(t.Context())
		if err := <-errCh; !errors.Is(err, ErrIdentifyLimiterStopped) {
			t.Fatalf("blocked Wait error = %v, want ErrIdentifyLimiterStopped", err)
		}
		if waited := time.Since(closedAt); waited != 0 {
			t.Fatalf("blocked Wait returned %v after Close, want at once", waited)
		}
		if err := limiter.Wait(t.Context(), 0); !errors.Is(err, ErrIdentifyLimiterStopped) {
			t.Fatalf("Wait after Close = %v, want ErrIdentifyLimiterStopped", err)
		}
	})
}

// TestIdentifyRateLimiterHonorsCancellation checks that a cancelled context
// releases a blocked Wait with the context's error.
func TestIdentifyRateLimiterHonorsCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		limiter := NewIdentifyRateLimiter(2*time.Minute, 500, time.Now)
		if err := limiter.Wait(t.Context(), 0); err != nil {
			t.Fatalf("first Wait failed: %v", err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() { errCh <- limiter.Wait(ctx, 0) }()
		synctest.Wait()

		cancel()
		if err := <-errCh; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled Wait error = %v, want context.Canceled", err)
		}
	})
}
