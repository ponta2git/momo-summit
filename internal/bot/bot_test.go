package bot

import (
	"context"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"momo-summit/internal/attendance"
)

func TestBotDrainRedrawsSessionSettledDuringShutdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started, commit := make(chan struct{}), make(chan struct{})
		store := &fakeEngineStore{
			scheduleFn: func(context.Context) (attendance.WorkSchedule, error) {
				return attendance.WorkSchedule{SessionAt: time.Now().Add(-time.Minute)}, nil
			},
			processDueFn: func(context.Context, time.Time, attendance.Roster) (attendance.DueOutcome, error) {
				close(started)
				<-commit
				return attendance.DueOutcome{DirtySessionIDs: []attendance.SessionID{testSessionID}}, nil
			},
		}
		reads := &renderReads{view: attendance.SessionView{Session: attendance.Session{
			AskMessageID: "1", LegacyID: testSessionID, Status: attendance.StatusCompleted,
			CandidateDate: attendance.DateFromTime(time.Now()),
		}}}
		dc := &fakeDiscord{}
		b := New(store, reads, dc, Options{
			Roster: testRoster(), Logger: slog.New(slog.DiscardHandler), MaxSleep: time.Hour,
			DiscordSendTimeout: time.Second, ShutdownGrace: time.Minute,
		})

		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		done := make(chan error, 1)
		go func() { done <- b.Run(ctx, nil) }()
		<-started
		stop()
		synctest.Wait() // The final transaction is still in flight when drain begins.
		close(commit)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		calls := dc.recorded()
		if len(calls) != 1 || calls[0].method != "EditChannelMessage" || len(calls[0].msg.Buttons) == 0 || !calls[0].msg.Buttons[0].Disabled {
			t.Fatalf("expected one final edit disabling the settled session's buttons, got %+v", calls)
		}
	})
}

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
