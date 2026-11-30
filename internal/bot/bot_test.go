package bot

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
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
		res := waitCommandReply(replyCh, engineDone, time.Second)
		if res.restarting || res.err != nil {
			t.Fatalf("lost committed reply when engineDone was closed: res=%+v", res)
		}
		replyCh <- commandReply{restarting: false}
	}
}

func TestEngineDeliverPendingConfirmAndDrain(t *testing.T) {
	t.Parallel()

	now := testNow
	validPayload := `{"kind":"ask","session_id":"` + testSessionID + `","candidate_date":"2026-11-27"}`
	head := &attendance.OutboxItem{
		ID:            "notice-1",
		DedupeKey:     attendance.SessionDedupeKey(testSessionID, attendance.NoticeKindAsk),
		PayloadJSON:   validPayload,
		NextAttemptAt: now,
		AttemptCount:  0,
		MaxAttempts:   10,
	}

	var confirms []attendance.DeliveryConfirm
	confirmErr := errors.New("db commit lost")
	store := &fakeEngineStore{
		scheduleFn: func(context.Context) (attendance.WorkSchedule, error) {
			return attendance.WorkSchedule{Head: head}, nil
		},
		completeFn: func(_ context.Context, _ time.Time, in attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error) {
			confirms = append(confirms, in)
			if confirmErr != nil {
				return attendance.DeliveryConfirmOutcome{}, confirmErr
			}
			head = nil
			return attendance.DeliveryConfirmOutcome{Kind: attendance.DeliveryConfirmed}, nil
		},
	}
	dc := &fakeDiscord{}
	opts := Options{
		Roster:               testRoster(),
		Logger:               slog.New(slog.DiscardHandler),
		Clock:                func() time.Time { return now },
		DiscordSendTimeout:   time.Second,
		OutboxBackoffInitial: time.Second,
		OutboxBackoffMax:     5 * time.Second,
		LoopBackoffInitial:   time.Second,
		LoopBackoffMax:       5 * time.Second,
		MaxSleep:             time.Hour,
	}
	e := newEngine(store, dc, nil, opts)

	// First cycle sends to Discord once, keeps pending in memory when DB confirm fails.
	if _, _, err := e.runCycle(t.Context()); err == nil {
		t.Fatal("expected confirm error")
	}
	if e.pending == nil || e.pending.MessageID != "1" || len(dc.recorded()) != 1 {
		t.Fatalf("pending = %+v, calls = %+v", e.pending, dc.recorded())
	}

	// Second cycle retries only DB confirmation without re-sending to Discord.
	if _, _, err := e.runCycle(t.Context()); err == nil {
		t.Fatal("expected second confirm error")
	}
	if len(dc.recorded()) != 1 || len(confirms) != 2 {
		t.Fatalf("calls = %d, confirms = %d, want 1 send and 2 confirms", len(dc.recorded()), len(confirms))
	}

	// Closing stopCh before Run starts triggers drain's final confirmation attempt.
	confirmErr = nil
	close(e.stopCh)
	e.Run(t.Context(), nil)
	if e.pending != nil || len(dc.recorded()) != 1 || len(confirms) != 3 {
		t.Fatalf("after drain: pending = %+v, calls = %d, confirms = %d", e.pending, len(dc.recorded()), len(confirms))
	}
}

func TestEngineDeliverFailureClassification(t *testing.T) {
	t.Parallel()

	now := testNow
	validPayload := `{"kind":"ask","session_id":"` + testSessionID + `","candidate_date":"2026-11-27"}`
	validKey := attendance.SessionDedupeKey(testSessionID, attendance.NoticeKindAsk)

	tests := []struct {
		name          string
		item          attendance.OutboxItem
		sendErr       error
		wantPermanent bool
		wantReason    string
		wantMinDelay  time.Duration
		wantSends     int
	}{
		{
			name:          "invalid json fails immediately without sending",
			item:          attendance.OutboxItem{ID: "n1", DedupeKey: validKey, PayloadJSON: "{", MaxAttempts: 10},
			wantPermanent: true,
			wantReason:    "invalid_payload",
		},
		{
			name:          "mismatched dedupe_key fails immediately without sending",
			item:          attendance.OutboxItem{ID: "n1", DedupeKey: "other:ask", PayloadJSON: validPayload, MaxAttempts: 10},
			wantPermanent: true,
			wantReason:    "invalid_payload",
		},
		{
			name:          "429 backs off honoring retry_after",
			item:          attendance.OutboxItem{ID: "n1", DedupeKey: validKey, PayloadJSON: validPayload, AttemptCount: 0, MaxAttempts: 10},
			sendErr:       &discord.Error{Kind: discord.ErrorKindRateLimited, HTTPStatus: http.StatusTooManyRequests, RetryAfter: time.Minute},
			wantPermanent: false,
			wantReason:    string(discord.ErrorKindRateLimited),
			wantMinDelay:  time.Minute,
			wantSends:     1,
		},
		{
			name:          "permanent 4xx marks FAILED before attempt limit",
			item:          attendance.OutboxItem{ID: "n1", DedupeKey: validKey, PayloadJSON: validPayload, AttemptCount: 0, MaxAttempts: 10},
			sendErr:       &discord.Error{Kind: discord.ErrorKindPermanent, HTTPStatus: http.StatusForbidden},
			wantPermanent: true,
			wantReason:    string(discord.ErrorKindPermanent),
			wantSends:     1,
		},
		{
			name:          "transient failure reaching max_attempts marks FAILED",
			item:          attendance.OutboxItem{ID: "n1", DedupeKey: validKey, PayloadJSON: validPayload, AttemptCount: 9, MaxAttempts: 10},
			sendErr:       &discord.Error{Kind: discord.ErrorKindTransient, HTTPStatus: http.StatusServiceUnavailable},
			wantPermanent: true,
			wantReason:    string(discord.ErrorKindTransient),
			wantSends:     1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got attendance.DeliveryFailure
			store := &fakeEngineStore{
				failFn: func(_ context.Context, _ time.Time, in attendance.DeliveryFailure) error {
					got = in
					return nil
				},
			}
			dc := &failingPost{err: tc.sendErr}
			e := newEngine(store, dc, nil, Options{
				Roster:               testRoster(),
				Logger:               slog.New(slog.DiscardHandler),
				Clock:                func() time.Time { return now },
				DiscordSendTimeout:   time.Second,
				OutboxBackoffInitial: time.Second,
				OutboxBackoffMax:     5 * time.Second,
			})
			if err := e.deliver(t.Context(), &tc.item); err != nil {
				t.Fatalf("deliver: %v", err)
			}
			if got.Permanent != tc.wantPermanent || got.ErrorCode != tc.wantReason || got.AttemptCount != tc.item.AttemptCount {
				t.Errorf("failure = %+v, want permanent=%v reason=%q attempt=%d", got, tc.wantPermanent, tc.wantReason, tc.item.AttemptCount)
			}
			if tc.wantMinDelay > 0 && got.NextAttemptAt.Sub(now) < tc.wantMinDelay {
				t.Errorf("next attempt = %v, want at least %v after %v", got.NextAttemptAt, tc.wantMinDelay, now)
			}
			if len(dc.recorded()) != tc.wantSends {
				t.Errorf("sends = %d, want %d", len(dc.recorded()), tc.wantSends)
			}
		})
	}
}
