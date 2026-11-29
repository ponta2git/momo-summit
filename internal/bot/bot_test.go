package bot

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestInteractionHandlersDrainAtIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var handlers interactionHandlers
		first, second := make(chan struct{}), make(chan struct{})
		handlers.start(func() { <-first })
		drained := handlers.drain()
		// An interaction arriving during drain can still get its private reply.
		handlers.start(func() { <-second })
		close(first)
		synctest.Wait()
		select {
		case <-drained:
			t.Fatal("drain finished while the second handler was active")
		default:
		}

		close(second)
		<-drained
		handlers.start(func() { t.Error("handler started after drain finished") })
		synctest.Wait()
	})
}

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
