package postgres

import (
	"maps"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/fieldtest"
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
		if (got.SessionID != "") != (want == attendance.WeeklyAskCreated) {
			t.Fatalf("EnsureWeeklyAsk(%v) = %+v: only a created ask names its session", at, got)
		}
		return got.SessionID
	}
	ensure(friday.Add(-time.Microsecond), attendance.WeeklyAskSkippedOutsideWindow)
	ensure(nov2026(27, 21, 30), attendance.WeeklyAskSkippedOutsideWindow)
	ensure(nov2026(28, 8, 0), attendance.WeeklyAskSkippedOutsideWindow)
	week := attendance.WeekKeyFromTime(friday)
	snap, err := store.LoadStatusSnapshot(ctx, week)
	assertResult(t, "snapshot after out-of-window checks", snap, err, attendance.StatusSnapshot{Week: week})
	if n := len(snapshotNotifications(t, db)); n != 0 {
		t.Fatalf("out-of-window checks enqueued %d notifications", n)
	}
	out, err := store.Ask(ctx, friday.Add(-time.Hour), testChannelID)
	assertResult(t, "early manual /ask", out, err, outcome(attendance.OutcomeAccepted))
	ensure(friday, attendance.WeeklyAskSkippedOccupied)
	sched, err := store.LoadWeeklySchedule(ctx, week)
	assertResult(t, "weekly schedule after the occupied skip", sched, err, nil)
	manual, err := store.LoadActiveSession(ctx)
	if err != nil || manual == nil || manual.Source != attendance.SourceManual {
		t.Fatalf("manual slot: %+v, %v", manual, err)
	}
	actor := testRoster().Members[0].UserID
	out, err = store.ConfirmCancel(ctx, friday, attendance.ConfirmCancelInput{SessionLegacyID: manual.LegacyID, Actor: actor})
	assertResult(t, "cancel manual", out, err, outcome(attendance.OutcomeAccepted, manual.ID))
	ensure(friday, attendance.WeeklyAskSkippedOccupied)
	sched, err = store.LoadWeeklySchedule(ctx, week)
	assertResult(t, "weekly schedule after the skip following /cancel", sched, err, nil)

	next := attendance.DeadlineOf(attendance.DateFromTime(friday.AddDate(0, 0, 7))).Add(-time.Microsecond)
	nextWeek, nextFriday := attendance.WeekKeyFromTime(next), attendance.DateFromTime(next)
	id := ensure(next, attendance.WeeklyAskCreated)
	ensure(next, attendance.WeeklyAskSkippedAlreadyExists)
	out, err = store.Ask(ctx, next, testChannelID)
	assertResult(t, "/ask after the weekly ask", out, err, outcome(attendance.OutcomeRejectedConflict))
	snap, err = store.LoadStatusSnapshot(ctx, nextWeek)
	assertResult(t, "weekly ask binding", snap, err, attendance.StatusSnapshot{
		Week:           nextWeek,
		WeeklySchedule: &attendance.WeeklySchedule{WeekKey: nextWeek, AutoSessionID: id},
		ActiveSession: &attendance.SessionView{Session: attendance.Session{
			ID: id, LegacyID: string(id), WeekKey: nextWeek, CandidateDate: nextFriday, Source: attendance.SourceWeeklyAuto,
			Status: attendance.StatusAsking, ChannelID: testChannelID, DeadlineAt: attendance.DeadlineOf(nextFriday),
		}},
	})
	stop := attendance.ConfirmCancelWeekInput{WeekKey: nextWeek, Actor: actor}
	rejectStop := func() {
		t.Helper()
		out, err := store.ConfirmCancelWeek(ctx, next, stop)
		assertResult(t, "stop after generation", out, err, outcome(attendance.OutcomeRejectedConflict))
	}
	rejectStop()
	out, err = store.ConfirmCancel(ctx, next, attendance.ConfirmCancelInput{SessionLegacyID: string(id), Actor: actor})
	assertResult(t, "cancel Friday auto", out, err, outcome(attendance.OutcomeAccepted, id))
	active, err := store.LoadActiveSession(ctx)
	assertResult(t, "active session after /cancel on Friday auto, which must not postpone", active, err, nil)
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
			date := attendance.DateFromTime(now)
			asking := attendance.Session{
				WeekKey: week, CandidateDate: date, Status: attendance.StatusAsking,
				ChannelID: testChannelID, DeadlineAt: attendance.DeadlineOf(date),
			}
			var want attendance.StatusSnapshot
			switch {
			case auto.out.Kind == attendance.WeeklyAskCreated:
				fieldtest.Assert(t, "losing command", cmd, outcome(attendance.OutcomeRejectedConflict))
				asking.ID, asking.LegacyID, asking.Source = auto.out.SessionID, string(auto.out.SessionID), attendance.SourceWeeklyAuto
				want = attendance.StatusSnapshot{
					Week:           week,
					WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: auto.out.SessionID},
					ActiveSession:  &attendance.SessionView{Session: asking},
				}
			case action == "ask":
				fieldtest.Assert(t, "losing weekly ask", auto.out, attendance.WeeklyAskOutcome{Kind: attendance.WeeklyAskSkippedOccupied})
				fieldtest.Assert(t, "winning /ask", cmd, outcome(attendance.OutcomeAccepted))
				if snap.ActiveSession == nil {
					t.Fatalf("no session after the winning /ask: %+v", snap)
				}
				id := snap.ActiveSession.Session.ID
				asking.ID, asking.LegacyID, asking.Source = id, string(id), attendance.SourceManual
				want = attendance.StatusSnapshot{Week: week, ActiveSession: &attendance.SessionView{Session: asking}}
			default:
				fieldtest.Assert(t, "losing weekly ask", auto.out, attendance.WeeklyAskOutcome{Kind: attendance.WeeklyAskSkippedDisabled})
				fieldtest.Assert(t, "winning stop", cmd, outcome(attendance.OutcomeAccepted))
				want = attendance.StatusSnapshot{
					Week:           week,
					WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, DisabledAt: &now, DisabledBy: testRoster().Members[0].UserID},
				}
			}
			fieldtest.Assert(t, "snapshot", snap, want)
		})
	}
}

func TestWeeklyDecisionsRequireTheirNotices(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	ctx := t.Context()
	now := nov2026(27, 10, 0)
	stop := attendance.ConfirmCancelWeekInput{WeekKey: attendance.WeekKeyFromTime(now), Actor: testRoster().Members[0].UserID}
	out, err := store.ConfirmCancelWeek(ctx, now.AddDate(0, 0, 7), stop)
	assertResult(t, "stale confirmation", out, err, outcome(attendance.OutcomeRejectedExpired))
	mustExec(t, db, "ALTER TABLE public.discord_notifications ADD CONSTRAINT test_block CHECK (family <> 'attendance')")
	if _, err := store.EnsureWeeklyAsk(ctx, now, testChannelID); err == nil {
		t.Fatal("generated without notice")
	}
	if _, err := store.ConfirmCancelWeek(ctx, now, stop); err == nil {
		t.Fatal("stopped without notice")
	}
	snap, err := store.LoadStatusSnapshot(ctx, stop.WeekKey)
	assertResult(t, "snapshot after the failed decisions", snap, err, attendance.StatusSnapshot{Week: stop.WeekKey})
	mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
	out, err = store.ConfirmCancelWeek(ctx, now, stop)
	assertResult(t, "stop", out, err, outcome(attendance.OutcomeAccepted))
	weekly, err := store.EnsureWeeklyAsk(ctx, now, testChannelID)
	assertResult(t, "weekly ask after the stop", weekly, err, attendance.WeeklyAskOutcome{Kind: attendance.WeeklyAskSkippedDisabled})
	out, err = store.Ask(ctx, now, testChannelID)
	assertResult(t, "manual /ask after the stop", out, err, outcome(attendance.OutcomeAccepted))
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
	loadView := func(id attendance.SessionID) attendance.SessionView {
		t.Helper()
		view, found, err := store.LoadSessionView(ctx, id)
		if err != nil || !found {
			t.Fatalf("LoadSessionView(%s) = found %t, %v", id, found, err)
		}
		return view
	}
	friday := mustDate(t, "2026-11-27")
	asking := attendance.SessionView{Session: attendance.Session{
		ID: weekly.SessionID, LegacyID: string(weekly.SessionID), WeekKey: mustWeekKey(t, "2026-W47"), CandidateDate: friday,
		Source: attendance.SourceWeeklyAuto, Status: attendance.StatusAsking, ChannelID: testChannelID, DeadlineAt: attendance.DeadlineOf(friday),
	}}
	fieldtest.Assert(t, "Friday after the failed absence", loadView(weekly.SessionID), asking)
	if !maps.Equal(before, snapshotNotifications(t, db)) {
		t.Fatal("failed absence changed the outbox")
	}
	mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
	out, err := store.ConfirmAbsent(ctx, now, confirm)
	assertResult(t, "absence retry", out, err, outcome(attendance.OutcomeAccepted, weekly.SessionID))
	child, err := store.LoadActiveSession(ctx)
	if err != nil || child == nil {
		t.Fatalf("Saturday after retry: %+v, %v", child, err)
	}
	saturday := mustDate(t, "2026-11-28")
	fieldtest.Assert(t, "Saturday after retry", loadView(child.ID), attendance.SessionView{Session: attendance.Session{
		ID: child.ID, LegacyID: string(child.ID), WeekKey: asking.Session.WeekKey, CandidateDate: saturday,
		Source: attendance.SourcePostponed, ParentSessionID: weekly.SessionID, PostponeCount: 1,
		Status: attendance.StatusAsking, ChannelID: testChannelID, DeadlineAt: attendance.DeadlineOf(saturday),
	}})
	postponed := asking
	postponed.Session.Status, postponed.Session.CancelReason = attendance.StatusPostponed, attendance.CancelReasonAbsent
	postponed.Responses = []attendance.Response{{MemberID: confirm.Actor, Choice: attendance.ChoiceAbsent, AnsweredAt: now}}
	fieldtest.Assert(t, "postponed Friday", loadView(weekly.SessionID), postponed)
	var retired string
	err = db.QueryRowContext(ctx, "SELECT cancel_reason FROM public.discord_notifications WHERE dedupe_key=$1 AND status='CANCELLED'", string(weekly.SessionID)+":ask").Scan(&retired)
	if err != nil || retired != "session_closed" || len(snapshotNotifications(t, db)) != 3 {
		t.Fatalf("Friday outbox closure: %s, %v", retired, err)
	}
	due, err := store.ProcessDue(ctx, nov2026(28, 21, 30), testRoster())
	assertResult(t, "Saturday due", due, err, attendance.DueOutcome{DirtySessionIDs: []attendance.SessionID{child.ID}})
	closed := loadView(child.ID).Session
	if closed.Status != attendance.StatusCompleted || closed.CancelReason != attendance.CancelReasonSaturdayCancelled {
		t.Fatalf("Saturday final closure: %+v", closed)
	}
}
