package discord

import (
	"errors"
	"testing"
	"time"
)

func TestIdentifyRateLimiterUnblocksOnClose(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.April, 24, 12, 0, 0, 0, time.UTC)
	limiter := NewIdentifyRateLimiter(2*time.Minute, 500, func() time.Time { return now })

	if err := limiter.Wait(t.Context(), 0); err != nil {
		t.Fatalf("first Wait failed: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- limiter.Wait(t.Context(), 0)
	}()

	time.Sleep(10 * time.Millisecond)
	limiter.Close(t.Context())

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrIdentifyLimiterStopped) {
			t.Fatalf("second Wait error = %v, want ErrIdentifyLimiterStopped", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Wait did not unblock promptly after Close")
	}
}
