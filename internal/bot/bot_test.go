package bot

import (
	"testing"
	"testing/synctest"
)

func TestInteractionHandlersDrainClosesAdmissionAndWaitsForActive(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var handlers interactionHandlers
		first := make(chan struct{})
		handlers.start(func() { <-first })

		drained := make(chan struct{})
		go func() {
			handlers.drain()
			close(drained)
		}()
		synctest.Wait()

		// Once drain begins, new handlers are dropped while active ones still finish.
		handlers.start(func() { t.Error("handler started after drain began") })
		synctest.Wait()
		select {
		case <-drained:
			t.Fatal("drain finished while an active handler was still running")
		default:
		}

		close(first)
		<-drained
	})
}
