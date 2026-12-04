package bot

import (
	"testing"
	"time"
)

// backoffBounds is the model JitteredBackoff must follow: the delay doubles
// from initial per attempt up to maxDur, and the jitter keeps it within
// [80%, 120%) of that base, never above maxDur.
func backoffBounds(initial, maxDur time.Duration, attempt int) (lo, hi time.Duration) {
	base := initial
	for range attempt - 1 {
		base = min(2*base, maxDur)
	}
	return time.Duration(float64(base) * 0.8), min(time.Duration(float64(base)*1.2), maxDur)
}

// TestJitteredBackoffFollowsCappedDoubling checks every attempt from 1 to 40,
// with many draws each, for caps that sit at various multiples of the
// initial delay. Each delay must lie within the model's bounds and the
// delays must actually vary. A Retry-After longer than the bound wins. The
// randomness is the implementation's own; the bounds hold for every draw.
func TestJitteredBackoffFollowsCappedDoubling(t *testing.T) {
	t.Parallel()
	for _, limits := range []struct{ initial, maxDur time.Duration }{
		{5 * time.Second, 5 * time.Minute}, // The production loop and outbox ranges.
		{time.Second, 10 * time.Second},
		{3 * time.Second, time.Minute},
		{time.Second, time.Second},
	} {
		checkBackoffAttempts(t, limits.initial, limits.maxDur)
	}
}

func checkBackoffAttempts(t *testing.T, initial, maxDur time.Duration) {
	t.Helper()
	for attempt := 1; attempt <= 40; attempt++ {
		lo, hi := backoffBounds(initial, maxDur, attempt)
		seen := make(map[time.Duration]bool)
		for range 200 {
			d := JitteredBackoff(initial, maxDur, attempt, 0)
			if d < lo-time.Nanosecond || d > hi {
				t.Fatalf("initial %v cap %v attempt %d: backoff %v outside [%v, %v]", initial, maxDur, attempt, d, lo, hi)
			}
			seen[d] = true
		}
		if len(seen) < 2 {
			t.Fatalf("initial %v cap %v attempt %d: 200 draws gave only %v, want jitter", initial, maxDur, attempt, seen)
		}

		if got := JitteredBackoff(initial, maxDur, attempt, hi+time.Nanosecond); got != hi+time.Nanosecond {
			t.Fatalf("initial %v cap %v attempt %d: Retry-After %v beyond the bound gave %v", initial, maxDur, attempt, hi+time.Nanosecond, got)
		}
		if got := JitteredBackoff(initial, maxDur, attempt, lo/2); got < lo-time.Nanosecond || got > hi {
			t.Fatalf("initial %v cap %v attempt %d: a shorter Retry-After %v replaced the backoff: %v", initial, maxDur, attempt, lo/2, got)
		}
	}
}

// TestJitteredBackoffNormalizesInputs pins the fallbacks for out-of-range
// arguments by comparing them with the equivalent in-range call's bounds.
func TestJitteredBackoffNormalizesInputs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                    string
		initial, maxDur         time.Duration
		attempt                 int
		wantInitial, wantMaxDur time.Duration
		wantAttempt             int
	}{
		{"non-positive initial becomes one second", 0, time.Minute, 1, time.Second, time.Minute, 1},
		{"cap below initial becomes initial", 10 * time.Second, time.Second, 3, 10 * time.Second, 10 * time.Second, 3},
		{"attempt below one is the first", time.Second, time.Minute, 0, time.Second, time.Minute, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lo, hi := backoffBounds(tc.wantInitial, tc.wantMaxDur, tc.wantAttempt)
			for range 100 {
				if d := JitteredBackoff(tc.initial, tc.maxDur, tc.attempt, 0); d < lo-time.Nanosecond || d > hi {
					t.Fatalf("backoff %v outside [%v, %v]", d, lo, hi)
				}
			}
		})
	}
}
