package bot

import (
	"testing"
	"time"
)

func TestJitteredBackoffBoundsAndRetryAfter(t *testing.T) {
	t.Parallel()

	initial := 5 * time.Second
	maxDur := 5 * time.Minute

	for attempt := 1; attempt <= 10; attempt++ {
		d := JitteredBackoff(initial, maxDur, attempt, 0)
		if d <= 0 || d > maxDur {
			t.Fatalf("attempt %d: backoff %v out of (0, %v]", attempt, d, maxDur)
		}
	}

	retryAfter := 10 * time.Minute
	if got := JitteredBackoff(initial, maxDur, 1, retryAfter); got != retryAfter {
		t.Fatalf("Retry-After not respected: got %v, want %v", got, retryAfter)
	}
}

func TestWaitCommandReplyRescuesCommittedResultWhenEngineCloses(t *testing.T) {
	t.Parallel()

	replyCh := make(chan commandReply, 1)
	engineDone := make(chan struct{})

	replyCh <- commandReply{restarting: false}
	close(engineDone)

	for range 100 {
		res, ok := waitCommandReply(replyCh, engineDone, time.Second)
		if !ok || res.restarting {
			t.Fatalf("lost committed reply when engineDone was closed: res=%+v ok=%v", res, ok)
		}
		replyCh <- commandReply{restarting: false}
	}
}
