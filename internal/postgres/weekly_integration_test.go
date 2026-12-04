package postgres

import (
	"maps"
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func TestWeeklyAskWindowAndSameDayPriority(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	ctx := t.Context()
	friday := nov2026(27, 8, 0)
	ensure := func(at time.Time, want attendance.WeeklyAskKind) attendance.SessionID {
		t.Helper()
		got, err := store.EnsureWeeklyAsk(ctx, at.UTC(), testChannelID)
		if err != nil || got.Kind != want {
			t.Fatalf("EnsureWeeklyAsk(%v) = %+v, %v, want %s", at, got, err, want)
		}
		return got.SessionID
	}
	ensure(friday.Add(-time.Microsecond), attendance.WeeklyAskSkippedOutsideWindow)
	ensure(nov2026(27, 21, 30), attendance.WeeklyAskSkippedOutsideWindow)
	ensure(nov2026(28, 8, 0), attendance.WeeklyAskSkippedOutsideWindow)
	snap, err := store.LoadStatusSnapshot(ctx, attendance.WeekKeyFromTime(friday))
	if err != nil || snap.ActiveSession != nil || snap.WeeklySchedule != nil || len(snapshotNotifications(t, db)) != 0 {
		t.Fatalf("out-of-window writes: %+v, %v", snap, err)
	}
	if out, err := store.Ask(ctx, friday.Add(-time.Hour), testChannelID); err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("early manual: %+v, %v", out, err)
	}
	ensure(friday, attendance.WeeklyAskSkippedOccupied)
	if sched, err := store.LoadWeeklySchedule(ctx, attendance.WeekKeyFromTime(friday)); err != nil || sched != nil {
		t.Fatalf("occupied skip leaked weekly schedule row: %+v, %v", sched, err)
	}
	manual, err := store.LoadActiveSession(ctx)
	if err != nil || manual == nil || manual.Source != attendance.SourceManual {
		t.Fatalf("manual slot: %+v, %v", manual, err)
	}
	actor := testRoster().Members[0].UserID
	if out, err := store.ConfirmCancel(ctx, friday, attendance.ConfirmCancelInput{SessionLegacyID: manual.LegacyID, Actor: actor}); err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("cancel manual: %+v, %v", out, err)
	}
	ensure(friday, attendance.WeeklyAskSkippedOccupied)
	if sched, err := store.LoadWeeklySchedule(ctx, attendance.WeekKeyFromTime(friday)); err != nil || sched != nil {
		t.Fatalf("post-cancel skip leaked weekly schedule row: %+v, %v", sched, err)
	}
	next := friday.AddDate(0, 0, 7)
	next = attendance.DeadlineOf(attendance.DateFromTime(next)).Add(-time.Microsecond)
	id := ensure(next, attendance.WeeklyAskCreated)
	ensure(next, attendance.WeeklyAskSkippedAlreadyExists)
	if out, err := store.Ask(ctx, next, testChannelID); err != nil || out.Kind != attendance.OutcomeRejectedConflict {
		t.Fatalf("auto-first /ask: %+v, %v", out, err)
	}
	snap, err = store.LoadStatusSnapshot(ctx, attendance.WeekKeyFromTime(next))
	if err != nil || snap.WeeklySchedule == nil || snap.WeeklySchedule.AutoSessionID != id || snap.ActiveSession == nil || snap.ActiveSession.Session.ID != id ||
		snap.ActiveSession.Session.Source != attendance.SourceWeeklyAuto || snap.ActiveSession.Session.LegacyID != string(id) || snap.ActiveSession.Session.CandidateDate.String() != "2026-12-04" {
		t.Fatalf("auto binding: %+v, %v", snap, err)
	}
	stop := attendance.ConfirmCancelWeekInput{WeekKey: snap.Week, Actor: actor}
	rejectStop := func() {
		t.Helper()
		if out, err := store.ConfirmCancelWeek(ctx, next, stop); err != nil || out.Kind != attendance.OutcomeRejectedConflict {
			t.Fatalf("stop after generation: %+v, %v", out, err)
		}
	}
	rejectStop()
	if out, err := store.ConfirmCancel(ctx, next, attendance.ConfirmCancelInput{SessionLegacyID: string(id), Actor: actor}); err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("cancel Friday auto: %+v, %v", out, err)
	}
	if active, err := store.LoadActiveSession(ctx); err != nil || active != nil {
		t.Fatalf("/cancel on Friday auto must not postpone: %+v, %v", active, err)
	}
	rejectStop()
	ensure(next, attendance.WeeklyAskSkippedAlreadyExists)
}

func TestWeeklyAskRacesManualOrStop(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"ask", "cancel_week"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			store, db := newIntegrationStore(t)
			ctx := t.Context()
			now := nov2026(27, 8, 0)
			week := attendance.WeekKeyFromTime(now)
			type result struct {
				out attendance.WeeklyAskOutcome
				err error
			}
			done := make(chan result, 1)
			go func() {
				out, err := store.EnsureWeeklyAsk(ctx, now, testChannelID)
				done <- result{out, err}
			}()
			var cmd attendance.CommandOutcome
			var err error
			if action == "ask" {
				cmd, err = store.Ask(ctx, now, testChannelID)
			} else {
				cmd, err = store.ConfirmCancelWeek(ctx, now, attendance.ConfirmCancelWeekInput{WeekKey: week, Actor: testRoster().Members[0].UserID})
			}
			auto := <-done
			if err != nil || auto.err != nil {
				t.Fatalf("command error %v, weekly error %v", err, auto.err)
			}
			snap, err := store.LoadStatusSnapshot(ctx, week)
			if err != nil || len(snapshotNotifications(t, db)) != 1 {
				t.Fatalf("expected exactly one winning notice, %v", err)
			}
			switch {
			case auto.out.Kind == attendance.WeeklyAskCreated:
				if cmd.Kind != attendance.OutcomeRejectedConflict || snap.WeeklySchedule == nil || snap.WeeklySchedule.AutoSessionID != auto.out.SessionID ||
					snap.ActiveSession == nil || snap.ActiveSession.Session.ID != auto.out.SessionID {
					t.Fatalf("auto won: %+v, %+v", cmd, snap)
				}
			case action == "ask":
				if cmd.Kind != attendance.OutcomeAccepted || auto.out.Kind != attendance.WeeklyAskSkippedOccupied ||
					snap.WeeklySchedule != nil || snap.ActiveSession == nil || snap.ActiveSession.Session.Source != attendance.SourceManual {
					t.Fatalf("manual winner: %+v, %+v, %+v", cmd, auto, snap)
				}
			default:
				if cmd.Kind != attendance.OutcomeAccepted || auto.out.Kind != attendance.WeeklyAskSkippedDisabled || snap.ActiveSession != nil || snap.WeeklySchedule == nil || snap.WeeklySchedule.DisabledAt == nil {
					t.Fatalf("stop winner: %+v, %+v, %+v", cmd, auto, snap)
				}
			}
		})
	}
}

func TestWeeklyDecisionsRequireTheirNotices(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	ctx := t.Context()
	now := nov2026(27, 10, 0)
	stop := attendance.ConfirmCancelWeekInput{WeekKey: attendance.WeekKeyFromTime(now), Actor: testRoster().Members[0].UserID}
	if out, err := store.ConfirmCancelWeek(ctx, now.AddDate(0, 0, 7), stop); err != nil || out.Kind != attendance.OutcomeRejectedExpired {
		t.Fatalf("stale confirmation: %+v, %v", out, err)
	}
	mustExec(t, db, "ALTER TABLE public.discord_notifications ADD CONSTRAINT test_block CHECK (family <> 'attendance')")
	if _, err := store.EnsureWeeklyAsk(ctx, now, testChannelID); err == nil {
		t.Fatal("generated without notice")
	}
	if _, err := store.ConfirmCancelWeek(ctx, now, stop); err == nil {
		t.Fatal("stopped without notice")
	}
	snap, err := store.LoadStatusSnapshot(ctx, stop.WeekKey)
	if err != nil || snap.WeeklySchedule != nil || snap.ActiveSession != nil {
		t.Fatalf("partial weekly decision: %+v, %v", snap, err)
	}
	mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
	if out, err := store.ConfirmCancelWeek(ctx, now, stop); err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("stop: %+v, %v", out, err)
	}
	if out, err := store.EnsureWeeklyAsk(ctx, now, testChannelID); err != nil || out.Kind != attendance.WeeklyAskSkippedDisabled {
		t.Fatalf("auto after stop: %+v, %v", out, err)
	}
	if out, err := store.Ask(ctx, now, testChannelID); err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("manual after stop: %+v, %v", out, err)
	}
}

func TestPostponementRollsBackIfSaturdayNoticeFails(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	ctx := t.Context()
	now := nov2026(27, 8, 0)
	weekly, err := store.EnsureWeeklyAsk(ctx, now, testChannelID)
	if err != nil || weekly.Kind != attendance.WeeklyAskCreated {
		t.Fatalf("Friday auto: %+v, %v", weekly, err)
	}
	insertRosterMembers(t, db, testRoster())
	confirm := attendance.ConfirmAbsentInput{SessionLegacyID: string(weekly.SessionID), Actor: testRoster().Members[0].UserID}
	// A distinguishable stored week ensures the child copies it from the parent.
	mustExec(t, db, "UPDATE public.sessions SET week_key='2026-W47' WHERE id=$1::uuid", weekly.SessionID)
	before := snapshotNotifications(t, db)
	mustExec(t, db, `ALTER TABLE public.discord_notifications ADD CONSTRAINT test_block
CHECK (payload->>'candidate_date' IS DISTINCT FROM '2026-11-28')`)
	if _, err := store.ConfirmAbsent(ctx, now, confirm); err == nil {
		t.Fatal("expected failure enqueuing Saturday recruitment")
	}
	view, found, err := store.LoadSessionView(ctx, weekly.SessionID)
	if err != nil || !found || view.Session.Status != attendance.StatusAsking || len(view.Responses) != 0 || !maps.Equal(before, snapshotNotifications(t, db)) {
		t.Fatalf("partial postponement: %+v, %v", view, err)
	}
	mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
	if out, err := store.ConfirmAbsent(ctx, now, confirm); err != nil || out.Kind != attendance.OutcomeAccepted {
		t.Fatalf("absence retry: %+v, %v", out, err)
	}
	child, err := store.LoadActiveSession(ctx)
	if err != nil || child == nil || child.WeekKey != view.Session.WeekKey || child.Source != attendance.SourcePostponed || child.CandidateDate.String() != "2026-11-28" ||
		!child.DeadlineAt.Equal(nov2026(28, 21, 30)) {
		t.Fatalf("Saturday after retry: %+v, %v", child, err)
	}
	view, found, err = store.LoadSessionView(ctx, weekly.SessionID)
	if err != nil || !found || view.Session.Status != attendance.StatusPostponed || view.Session.CancelReason != attendance.CancelReasonAbsent ||
		attendance.MemberChoice(view.Responses, confirm.Actor) != attendance.ChoiceAbsent {
		t.Fatalf("postponed parent: %+v, %v", view, err)
	}
	var retired string
	err = db.QueryRowContext(ctx, "SELECT cancel_reason FROM public.discord_notifications WHERE dedupe_key=$1 AND status='CANCELLED'", string(weekly.SessionID)+":ask").Scan(&retired)
	if err != nil || retired != "session_closed" || len(snapshotNotifications(t, db)) != 3 {
		t.Fatalf("Friday outbox closure: %s, %v", retired, err)
	}
	if out, err := store.ProcessDue(ctx, nov2026(28, 21, 30), testRoster()); err != nil || len(out.DirtySessionIDs) != 1 {
		t.Fatalf("Saturday due: %+v, %v", out, err)
	}
	childView, found, err := store.LoadSessionView(ctx, child.ID)
	if err != nil || !found || childView.Session.Status != attendance.StatusCompleted || childView.Session.CancelReason != attendance.CancelReasonSaturdayCancelled {
		t.Fatalf("Saturday final closure: %+v, %v", childView, err)
	}
}
