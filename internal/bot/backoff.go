package bot

import (
	"math/rand/v2"
	"time"
)

// JitteredBackoff computes an exponential backoff capped at maxDur with +/-20%
// jitter, honoring retryAfter whenever it is longer than the computed delay.
func JitteredBackoff(initial, maxDur time.Duration, attempt int, retryAfter time.Duration) time.Duration {
	if initial <= 0 {
		initial = time.Second
	}
	if maxDur < initial {
		maxDur = initial
	}
	if attempt < 1 {
		attempt = 1
	}

	delay := initial
	for i := 1; i < attempt && delay < maxDur; i++ {
		if delay > maxDur/2 {
			delay = maxDur
			break
		}
		delay *= 2
	}

	// Apply +/-20% jitter using non-cryptographic randomness.
	//nolint:gosec // backoff jitter does not require cryptographic randomness
	factor := 0.8 + rand.Float64()*0.4
	jittered := min(time.Duration(float64(delay)*factor), maxDur)
	if retryAfter > jittered {
		return retryAfter
	}
	return jittered
}
