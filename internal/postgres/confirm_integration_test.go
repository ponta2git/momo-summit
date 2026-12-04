package postgres

import (
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"momo-summit/internal/attendance"
	"momo-summit/internal/fieldtest"
)

// A migrated session's canonical and external UUIDs can differ. Only the
// latter scopes the dialog and the outbox keys.
func TestCancelDecidedRetiresOnlyItsUnsentNotices(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	ctx := t.Context()
	actor := testRoster().Members[0].UserID
	now := nov2026(27, 22, 0)
	start, reminder := nov2026(27, 23, 0), nov2026(27, 22, 45)
	fixture := sessionFixture{
		status: attendance.StatusDecided, source: attendance.SourceWeeklyAuto,
		date: "2026-11-27", createdAt: now, decidedStartAt: &start, reminderAt: &reminder,
	}
	id := insertSessionFixture(t, db, fixture)
	legacy := uuid.NewString()
	mustExec(t, db, "UPDATE public.sessions SET legacy_id=$1", legacy)
	want := fixture.loaded(t, id)
	want.LegacyID = legacy
	// The preview reads only the columns interaction checks use, so the
	// start time stays unset.
	preview := want
	preview.DecidedStartAt = nil
	active, err := store.LoadActiveSession(ctx)
	assertResult(t, "LoadActiveSession", active, err, &preview)
	if active.DeadlineAt.Location() != attendance.JST || active.ReminderAt.Location() != attendance.JST {
		t.Fatalf("LoadActiveSession times = %v, %v, want JST", active.DeadlineAt, active.ReminderAt)
	}
	week := attendance.WeekKeyFromTime(now)
	insertWeeklySchedule(t, db, week.String(), id, nil, "")
	for _, row := range []notificationFixture{
		{id: legacy + ":ask", family: "attendance", status: "PENDING"},
		{id: legacy + ":decided", family: "attendance", status: "FAILED"},
		{id: legacy + ":reminder", family: "attendance", status: "FAILED", purged: true},
		{id: legacy + ":postponed", family: "attendance", status: "DELIVERED"},
		{id: legacy + ":cancelled", family: "result", status: "PENDING"},
		{id: legacy + ":unrelated", family: "attendance", status: "PENDING"},
		{id: id + ":decided", family: "attendance", status: "PENDING"},
		{id: attendance.WeeklyDisabledDedupeKey(week), family: "attendance", status: "PENDING"},
	} {
		row.createdAt = now
		insertNotification(t, db, row)
	}
	before := snapshotNotifications(t, db)
	confirm := func(at time.Time, target string, want attendance.CommandOutcome) {
		t.Helper()
		out, err := store.ConfirmCancel(ctx, at, attendance.ConfirmCancelInput{SessionLegacyID: target, Actor: actor})
		assertResult(t, fmt.Sprintf("ConfirmCancel(%v, %s)", at, target), out, err, want)
	}
	confirm(now, id, outcome(attendance.OutcomeRejectedNotFound))
	confirm(reminder, legacy, outcome(attendance.OutcomeRejectedExpired))
	absent, err := store.ConfirmAbsent(ctx, now, attendance.ConfirmAbsentInput{SessionLegacyID: legacy, Actor: actor})
	assertResult(t, "absence after decision", absent, err, outcome(attendance.OutcomeRejectedNotActive))
	if !maps.Equal(before, snapshotNotifications(t, db)) {
		t.Fatal("rejected confirmation touched the outbox")
	}
	at := reminder.Add(-time.Microsecond)
	// The redraw names the canonical session, not the dialog's legacy ID.
	confirm(at, legacy, outcome(attendance.OutcomeAccepted, attendance.SessionID(id)))
	after := snapshotNotifications(t, db)
	if len(after) != len(before)+1 {
		t.Fatalf("notification count = %d, want %d", len(after), len(before)+1)
	}
	for _, key := range []string{legacy + ":ask", legacy + ":decided"} {
		var reason string
		var terminal time.Time
		err := db.QueryRowContext(ctx, "SELECT cancel_reason, terminal_at FROM public.discord_notifications WHERE id=$1 AND status='CANCELLED'", key).Scan(&reason, &terminal)
		if err != nil || reason != "session_cancelled" || !terminal.Equal(at) {
			t.Fatalf("%s: %s at %s, %v", key, reason, terminal, err)
		}
		delete(before, key)
	}
	for key, row := range before {
		if after[key] != row {
			t.Fatalf("changed unrelated notification %s", key)
		}
	}
	confirm(at, legacy, outcome(attendance.OutcomeRejectedNotActive))
	due, err := store.ProcessDue(ctx, start, testRoster())
	assertResult(t, "ProcessDue at the cancelled start", due, err, attendance.DueOutcome{})
	if !maps.Equal(after, snapshotNotifications(t, db)) {
		t.Fatal("cancel replay or reminder changed the outbox")
	}
	var events, sessions int
	err = db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM public.held_events), (SELECT count(*) FROM public.sessions)").Scan(&events, &sessions)
	if err != nil || events != 0 || sessions != 1 {
		t.Fatalf("events %d sessions %d: %v", events, sessions, err)
	}
	snap, err := store.LoadStatusSnapshot(ctx, week)
	assertResult(t, "snapshot after cancel", snap, err, attendance.StatusSnapshot{
		Week:           week,
		WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: attendance.SessionID(id)},
	})
	want.Status, want.CancelReason = attendance.StatusCompleted, attendance.CancelReasonManualCancelled
	view, found, err := store.LoadSessionView(ctx, attendance.SessionID(id))
	if !found {
		t.Fatal("cancelled session not found")
	}
	assertResult(t, "cancelled session", view, err, attendance.SessionView{Session: want})
}

func TestConfirmationRollbackAndRetry(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"absent", "cancel"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			store, db := newIntegrationStore(t)
			id := askingWithAnswers(t, db, 1)
			now := nov2026(26, 21, 29)
			actor := testRoster().Members[0].UserID
			insertNotification(t, db, notificationFixture{id: id + ":ask", family: "attendance", status: "FAILED", createdAt: now})
			before := snapshotNotifications(t, db)
			confirm := func(at time.Time, target string) (attendance.CommandOutcome, error) {
				if action == "absent" {
					return store.ConfirmAbsent(t.Context(), at, attendance.ConfirmAbsentInput{SessionLegacyID: target, Actor: actor})
				}
				return store.ConfirmCancel(t.Context(), at, attendance.ConfirmCancelInput{SessionLegacyID: target, Actor: actor})
			}
			loadView := func() attendance.SessionView {
				t.Helper()
				view, found, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
				if err != nil || !found {
					t.Fatalf("LoadSessionView = found %t, %v", found, err)
				}
				return view
			}
			asking := loadView()
			// A different, already closed session must never redirect to the active one.
			old := insertSessionFixture(t, db, sessionFixture{status: attendance.StatusCompleted, date: "2026-11-25", createdAt: now.AddDate(0, 0, -1)})
			out, err := confirm(now, old)
			assertResult(t, "stale dialog", out, err, outcome(attendance.OutcomeRejectedNotActive))
			out, err = confirm(nov2026(26, 21, 30), id)
			assertResult(t, "at the deadline", out, err, outcome(attendance.OutcomeRejectedExpired))
			mustExec(t, db, "ALTER TABLE public.discord_notifications ADD CONSTRAINT test_block CHECK (status <> 'PENDING')")
			if _, err := confirm(now, id); err == nil {
				t.Fatal("expected mandatory notice failure")
			}
			fieldtest.Assert(t, "session after the failed confirmation", loadView(), asking)
			if !maps.Equal(before, snapshotNotifications(t, db)) {
				t.Fatal("failed confirmation changed the outbox")
			}
			mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
			out, err = confirm(now, id)
			assertResult(t, "retry", out, err, outcome(attendance.OutcomeAccepted, attendance.SessionID(id)))

			closed, noticeReason := asking, "session_closed"
			closed.Session.Status, closed.Session.CancelReason = attendance.StatusCompleted, attendance.CancelReasonAbsent
			closed.Responses = []attendance.Response{{MemberID: actor, Choice: attendance.ChoiceAbsent, AnsweredAt: now}}
			if action == "cancel" {
				closed.Session.CancelReason, closed.Responses, noticeReason = attendance.CancelReasonManualCancelled, asking.Responses, "session_cancelled"
			}
			fieldtest.Assert(t, "closed session", loadView(), closed)
			var retired string
			err = db.QueryRowContext(t.Context(), "SELECT cancel_reason FROM public.discord_notifications WHERE id=$1 AND status='CANCELLED' AND terminal_at=$2", id+":ask", now).Scan(&retired)
			if err != nil || retired != noticeReason {
				t.Fatalf("retired recruitment: %s, %v", retired, err)
			}
			due, err := store.ProcessDue(t.Context(), now.AddDate(0, 0, 1), testRoster())
			assertResult(t, "due after closure", due, err, attendance.DueOutcome{})
			var sessions, events int
			err = db.QueryRowContext(t.Context(), "SELECT (SELECT count(*) FROM public.sessions), (SELECT count(*) FROM public.held_events)").Scan(&sessions, &events)
			if err != nil || sessions != 2 || events != 0 || len(snapshotNotifications(t, db)) != 2 {
				t.Fatalf("after closure: sessions %d, held events %d, %v", sessions, events, err)
			}
			out, err = store.Ask(t.Context(), now, testChannelID)
			assertResult(t, "same day after closure", out, err, outcome(attendance.OutcomeRejectedConflict))
		})
	}
}

func TestCancelRacesDeadline(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	id := askingWithAnswers(t, db, 3)
	deadline := nov2026(26, 21, 30)
	timer := make(chan error, 1)
	go func() {
		_, err := store.ProcessDue(t.Context(), deadline, testRoster())
		timer <- err
	}()
	out, err := store.ConfirmCancel(t.Context(), deadline.Add(-time.Microsecond), attendance.ConfirmCancelInput{SessionLegacyID: id, Actor: testRoster().Members[1].UserID})
	if timerErr := <-timer; err != nil || timerErr != nil {
		t.Fatalf("cancel: %v, timer: %v", err, timerErr)
	}
	reason, kind := attendance.CancelReasonDeadlineUnanswered, attendance.NoticeKindCancelled
	if out.Kind == attendance.OutcomeAccepted {
		reason, kind = attendance.CancelReasonManualCancelled, attendance.NoticeKindManualCancelled
	} else if out.Kind != attendance.OutcomeRejectedNotActive {
		t.Fatalf("cancel: %+v", out)
	}
	var sessionReason, noticeKey string
	err = db.QueryRowContext(t.Context(), `SELECT s.cancel_reason, n.dedupe_key FROM public.sessions s CROSS JOIN public.discord_notifications n WHERE s.status='COMPLETED' AND n.status='PENDING'`).Scan(&sessionReason, &noticeKey)
	if err != nil || sessionReason != string(reason) || noticeKey != attendance.SessionDedupeKey(id, kind) || len(snapshotNotifications(t, db)) != 1 {
		t.Fatalf("result %s, notice %s, %v", sessionReason, noticeKey, err)
	}
}
