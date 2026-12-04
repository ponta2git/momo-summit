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

	committed := commandReply{outcome: attendance.CommandOutcome{Kind: attendance.OutcomeAccepted}}
	replyCh <- committed
	close(engineDone)

	for range 100 {
		res := waitCommandReply(replyCh, engineDone, time.Second)
		if res.err != nil || res.outcome.Kind != attendance.OutcomeAccepted {
			t.Fatalf("lost committed reply when engineDone was closed: res=%+v", res)
		}
		replyCh <- committed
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

func TestEngineBindsSentRecruitmentBeforeQueuedCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var attempts int
		bound := false
		store := &fakeEngineStore{
			completeFn: func(context.Context, time.Time, attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error) {
				attempts++
				if attempts == 1 {
					return attendance.DeliveryConfirmOutcome{}, errors.New("temporary DB failure")
				}
				bound = true
				return attendance.DeliveryConfirmOutcome{Kind: attendance.DeliveryConfirmed}, nil
			},
		}
		e := newEngine(store, &fakeDiscord{}, nil, Options{
			Clock:                  time.Now,
			Logger:                 slog.New(slog.DiscardHandler),
			MaxSleep:               time.Hour,
			CommandEnqueueDeadline: time.Minute,
			LoopBackoffInitial:     10 * time.Millisecond,
			LoopBackoffMax:         10 * time.Millisecond,
		})
		e.pending = &attendance.DeliveryConfirm{NotificationID: "sent-ask", SessionID: testSessionID, MessageID: "1", IsInitialAsk: true}
		reply := e.enqueue(func(context.Context, EngineStore, time.Time) (attendance.CommandOutcome, error) {
			if !bound {
				return attendance.CommandOutcome{}, errors.New("cancel overtook the pending delivery confirmation")
			}
			return attendance.CommandOutcome{Kind: attendance.OutcomeAccepted}, nil
		})
		go e.Run(t.Context(), nil)
		defer func() {
			close(e.stopCh)
			<-e.Done()
		}()
		res := <-reply
		if res.err != nil || res.outcome.Kind != attendance.OutcomeAccepted || attempts != 2 {
			t.Fatalf("queued cancel = %+v (confirm attempts = %d)", res, attempts)
		}
	})
}

// TestEngineAnswersQueuedCommandsItDoesNotRun checks that a command waiting in
// the queue past its deadline, or until the engine stops, is answered with the
// error the router turns into a retry hint, and never runs.
func TestEngineAnswersQueuedCommandsItDoesNotRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		queued time.Duration // how long the command waits before the loop starts
		stop   bool          // whether the engine stops before taking the command
		want   error
	}{
		{name: "deadline passed while queued", queued: 2 * time.Second, want: errBusy},
		{name: "engine stopped while queued", stop: true, want: errRestarting},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEngine(&fakeEngineStore{}, &fakeDiscord{}, nil, Options{
					Clock:                  time.Now,
					Logger:                 slog.New(slog.DiscardHandler),
					MaxSleep:               time.Hour,
					CommandEnqueueDeadline: time.Second,
					LoopBackoffInitial:     time.Second,
					LoopBackoffMax:         time.Second,
				})
				ran := false
				reply := e.enqueue(func(context.Context, EngineStore, time.Time) (attendance.CommandOutcome, error) {
					ran = true
					return attendance.CommandOutcome{Kind: attendance.OutcomeAccepted}, nil
				})
				time.Sleep(tc.queued)
				if tc.stop {
					close(e.stopCh)
				}
				go e.Run(t.Context(), nil)
				res := <-reply
				if !tc.stop {
					close(e.stopCh)
				}
				<-e.Done()
				if !errors.Is(res.err, tc.want) || ran {
					t.Fatalf("reply = %+v, ran = %v; want %v without running", res, ran, tc.want)
				}
			})
		})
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

func TestEngineTimerOpensFridayRecruitment(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		open := time.Date(2026, time.November, 27, 8, 0, 0, 0, attendance.JST)
		var checks []time.Time
		store := &fakeEngineStore{
			weeklyFn: func(_ context.Context, now time.Time, _ string) (attendance.WeeklyAskOutcome, error) {
				checks = append(checks, now)
				return attendance.WeeklyAskOutcome{Kind: attendance.WeeklyAskSkippedDisabled}, nil
			},
		}
		e := newEngine(store, &fakeDiscord{}, nil, Options{
			Logger: slog.New(slog.DiscardHandler), Clock: func() time.Time { return open.Add(time.Since(start) - time.Second) },
			MaxSleep: time.Hour, LoopBackoffInitial: time.Second,
		})
		go e.Run(t.Context(), nil)
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		close(e.stopCh)
		<-e.Done()
		if len(checks) != 1 || !checks[0].Equal(open) {
			t.Fatalf("Friday timer checks = %v, want one at %v", checks, open)
		}
	})
}

func TestEngineFridayStartupChecksWeeklyAfterSettlementBeforeReady(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		friday := time.Date(2026, time.November, 27, 9, 0, 0, 0, attendance.JST)
		overdue := friday.Add(-time.Hour)
		futureDeadline := friday.Add(12 * time.Hour)

		sessionAt := overdue
		var dueCalls, weeklyCalls, readyCalls int
		store := &fakeEngineStore{
			scheduleFn: func(context.Context) (attendance.WorkSchedule, error) {
				return attendance.WorkSchedule{SessionAt: sessionAt}, nil
			},
			processDueFn: func(context.Context, time.Time, attendance.Roster) (attendance.DueOutcome, error) {
				dueCalls++
				sessionAt = time.Time{}
				return attendance.DueOutcome{DirtySessionIDs: []attendance.SessionID{testSessionID}}, nil
			},
			weeklyFn: func(_ context.Context, _ time.Time, channelID string) (attendance.WeeklyAskOutcome, error) {
				weeklyCalls++
				if channelID != testChannelID {
					t.Errorf("EnsureWeeklyAsk channel = %q, want %q", channelID, testChannelID)
				}
				if readyCalls != 0 {
					t.Error("onReady fired before weekly recruitment check succeeded")
				}
				if weeklyCalls == 1 {
					return attendance.WeeklyAskOutcome{}, errors.New("temporary DB error")
				}
				sessionAt = futureDeadline
				return attendance.WeeklyAskOutcome{Kind: attendance.WeeklyAskCreated, SessionID: "22222222-3333-4444-8555-666666666666"}, nil
			},
		}
		dc := &fakeDiscord{}
		opts := Options{
			ChannelID:            testChannelID,
			Roster:               testRoster(),
			Logger:               slog.New(slog.DiscardHandler),
			Clock:                func() time.Time { return friday.Add(time.Since(start)) },
			LoopBackoffInitial:   10 * time.Millisecond,
			LoopBackoffMax:       10 * time.Millisecond,
			MaxSleep:             time.Hour,
			RendererMaxRetrySpan: time.Minute,
		}
		rend := newRenderer(&fakeReads{}, dc, opts)
		e := newEngine(store, dc, rend, opts)

		go e.Run(t.Context(), func() {
			readyCalls++
			// Wake once more while an active non-due session exists to verify
			// EnsureWeeklyAsk is not polled redundantly.
			e.Wake()
		})
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		close(e.stopCh)
		<-e.Done()

		if dueCalls != 1 || weeklyCalls != 2 || readyCalls != 1 {
			t.Fatalf("due=%d weekly=%d ready=%d, want 1, 2, 1", dueCalls, weeklyCalls, readyCalls)
		}
		if dirty := rend.takeDue(friday, true); len(dirty) != 1 {
			t.Fatalf("settled session must stay dirty despite weekly error: %+v", dirty)
		}
	})
}

func TestEngineSettlesDueBeforeReadyAndMarksDirtyOnCommitError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		deadline := time.Now()
		due := true
		readyCalls := 0
		var dueCalls int
		store := &fakeEngineStore{
			scheduleFn: func(context.Context) (attendance.WorkSchedule, error) {
				if due {
					return attendance.WorkSchedule{SessionAt: deadline}, nil
				}
				return attendance.WorkSchedule{}, nil
			},
			processDueFn: func(context.Context, time.Time, attendance.Roster) (attendance.DueOutcome, error) {
				dueCalls++
				if dueCalls == 1 {
					return attendance.DueOutcome{}, errors.New("db unreachable")
				}
				// Simulate an ambiguous commit reply: DB committed so the next
				// schedule reload sees no due session, yet redraw is still required.
				due = false
				return attendance.DueOutcome{DirtySessionIDs: []attendance.SessionID{testSessionID}}, errors.New("commit reply lost")
			},
		}
		dc := &fakeDiscord{}
		opts := Options{
			Roster:               testRoster(),
			Logger:               slog.New(slog.DiscardHandler),
			Clock:                time.Now,
			DiscordSendTimeout:   time.Second,
			LoopBackoffInitial:   10 * time.Millisecond,
			LoopBackoffMax:       10 * time.Millisecond,
			MaxSleep:             time.Hour,
			RendererMaxRetrySpan: time.Minute,
		}
		rend := newRenderer(&fakeReads{}, dc, opts)
		e := newEngine(store, dc, rend, opts)

		go e.Run(t.Context(), func() {
			readyCalls++
			close(e.stopCh)
		})
		<-e.Done()

		if dueCalls != 2 || readyCalls != 1 {
			t.Fatalf("dueCalls=%d readyCalls=%d, want 2 and 1", dueCalls, readyCalls)
		}
		if len(rend.takeDue(time.Now(), true)) != 1 {
			t.Fatal("settled session was not marked dirty on renderer")
		}
	})
}

func TestEngineDeliverReminderExpiryAndNonInitialConfirm(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	start := time.Date(2026, time.April, 24, 22, 0, 0, 0, attendance.JST)
	payload := attendance.NoticePayload{
		Kind:      attendance.NoticeKindReminder,
		SessionID: testSessionID,
		StartAt:   &start,
	}
	for _, m := range roster.Members {
		payload.Participants = append(payload.Participants, attendance.NoticeParticipant{MemberID: m.UserID})
	}
	body, _, err := payload.MarshalPayload()
	if err != nil {
		t.Fatal(err)
	}
	item := attendance.OutboxItem{
		ID:          "rem-1",
		DedupeKey:   payload.DedupeKey(),
		PayloadJSON: body,
		MaxAttempts: 10,
	}

	// At start_at, the reminder is cancelled without contacting Discord.
	var cancelledID string
	var cancelledAt time.Time
	dc := &fakeDiscord{}
	e := newEngine(&fakeEngineStore{
		cancelExpiredFn: func(_ context.Context, at time.Time, id string) error {
			cancelledAt, cancelledID = at, id
			return nil
		},
	}, dc, nil, Options{
		Roster: roster, Logger: slog.New(slog.DiscardHandler),
		Clock: func() time.Time { return start }, DiscordSendTimeout: time.Second,
	})
	if err := e.deliver(t.Context(), &item); err != nil {
		t.Fatalf("deliver expired: %v", err)
	}
	if cancelledID != item.ID || !cancelledAt.Equal(start) || len(dc.recorded()) != 0 {
		t.Fatalf("expired reminder: id=%q at=%v sends=%d", cancelledID, cancelledAt, len(dc.recorded()))
	}

	// Just before start_at, the reminder is sent and confirmed with IsInitialAsk=false.
	var confirmed attendance.DeliveryConfirm
	dc = &fakeDiscord{}
	e = newEngine(&fakeEngineStore{
		completeFn: func(_ context.Context, _ time.Time, in attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error) {
			confirmed = in
			return attendance.DeliveryConfirmOutcome{Kind: attendance.DeliveryConfirmed}, nil
		},
	}, dc, nil, Options{
		Roster: roster, Logger: slog.New(slog.DiscardHandler),
		Clock: func() time.Time { return start.Add(-time.Microsecond) }, DiscordSendTimeout: time.Second,
	})
	if err := e.deliver(t.Context(), &item); err != nil {
		t.Fatalf("deliver active: %v", err)
	}
	if confirmed.NotificationID != item.ID || confirmed.IsInitialAsk || len(dc.recorded()) != 1 {
		t.Fatalf("active reminder: confirm=%+v sends=%d", confirmed, len(dc.recorded()))
	}
}
