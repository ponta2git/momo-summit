package postgres

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"momo-summit/internal/attendance"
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
	id := insertSessionFixture(t, db, sessionFixture{
		status: attendance.StatusDecided, source: attendance.SourceWeeklyAuto,
		date: "2026-11-27", createdAt: now, decidedStartAt: &start, reminderAt: &reminder,
	})
	legacy := uuid.NewString()
	mustExec(t, db, "UPDATE public.sessions SET legacy_id=$1", legacy)
	if active, err := store.LoadActiveSession(ctx); err != nil || active == nil || active.LegacyID != legacy ||
		active.DeadlineAt.Location() != attendance.JST || active.ReminderAt == nil ||
		!active.ReminderAt.Equal(reminder) || active.ReminderAt.Location() != attendance.JST {
		t.Fatalf("LoadActiveSession = %+v, %v", active, err)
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
	confirm := func(at time.Time, target string, want attendance.OutcomeKind) {
		t.Helper()
		out, err := store.ConfirmCancel(ctx, at, attendance.ConfirmCancelInput{SessionLegacyID: target, Actor: actor})
		if err != nil || out.Kind != want || (len(out.DirtySessionIDs) > 0) != (want == attendance.OutcomeAccepted) {
			t.Fatalf("cancel(%s,%s) = %+v, %v, want %s", at, target, out, err, want)
		}
	}
	confirm(now, id, attendance.OutcomeRejectedNotFound)
	confirm(reminder, legacy, attendance.OutcomeRejectedExpired)
	if out, err := store.ConfirmAbsent(ctx, now, attendance.ConfirmAbsentInput{SessionLegacyID: legacy, Actor: actor}); err != nil || out.Kind != attendance.OutcomeRejectedNotActive {
		t.Fatalf("absence after decision: %+v, %v", out, err)
	}
	if !maps.Equal(before, snapshotNotifications(t, db)) {
		t.Fatal("rejected confirmation touched the outbox")
	}
	at := reminder.Add(-time.Microsecond)
	confirm(at, legacy, attendance.OutcomeAccepted)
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
	confirm(at, legacy, attendance.OutcomeRejectedNotActive)
	if out, err := store.ProcessDue(ctx, start, testRoster()); err != nil || len(out.DirtySessionIDs) != 0 || !maps.Equal(after, snapshotNotifications(t, db)) {
		t.Fatalf("cancel replay or reminder changed state: %+v, %v", out, err)
	}
	var events, sessions int
	err := db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM public.held_events), (SELECT count(*) FROM public.sessions)").Scan(&events, &sessions)
	if err != nil || events != 0 || sessions != 1 {
		t.Fatalf("events %d sessions %d: %v", events, sessions, err)
	}
	snap, err := store.LoadStatusSnapshot(ctx, week)
	if err != nil || snap.ActiveSession != nil || snap.WeeklySchedule == nil || snap.WeeklySchedule.AutoSessionID != attendance.SessionID(id) || snap.WeeklySchedule.DisabledAt != nil {
		t.Fatalf("weekly schedule after cancel: %+v, %v", snap, err)
	}
	view, found, err := store.LoadSessionView(ctx, attendance.SessionID(id))
	if err != nil || !found || view.Session.Status != attendance.StatusCompleted || view.Session.CancelReason != attendance.CancelReasonManualCancelled || view.Session.ReminderSentAt != nil {
		t.Fatalf("cancelled session: %+v, %v", view, err)
	}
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
			// A different, already closed session must never redirect to the active one.
			old := insertSessionFixture(t, db, sessionFixture{status: attendance.StatusCompleted, date: "2026-11-25", createdAt: now.AddDate(0, 0, -1)})
			if out, err := confirm(now, old); err != nil || out.Kind != attendance.OutcomeRejectedNotActive {
				t.Fatalf("stale dialog: %+v, %v", out, err)
			}
			if out, err := confirm(nov2026(26, 21, 30), id); err != nil || out.Kind != attendance.OutcomeRejectedExpired {
				t.Fatalf("deadline: %+v, %v", out, err)
			}
			mustExec(t, db, "ALTER TABLE public.discord_notifications ADD CONSTRAINT test_block CHECK (status <> 'PENDING')")
			if _, err := confirm(now, id); err == nil {
				t.Fatal("expected mandatory notice failure")
			}
			view, _, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
			if err != nil || view.Session.Status != attendance.StatusAsking || attendance.MemberChoice(view.Responses, actor) != attendance.ChoiceT2200 || !maps.Equal(before, snapshotNotifications(t, db)) {
				t.Fatalf("partial confirmation: %+v, %v", view, err)
			}
			mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
			if out, err := confirm(now, id); err != nil || out.Kind != attendance.OutcomeAccepted || !slices.Equal(out.DirtySessionIDs, []attendance.SessionID{attendance.SessionID(id)}) {
				t.Fatalf("retry: %+v, %v", out, err)
			}
			reason, choice, noticeReason := "absent", attendance.ChoiceAbsent, "session_closed"
			if action == "cancel" {
				reason, choice, noticeReason = "manual_cancelled", attendance.ChoiceT2200, "session_cancelled"
			}
			view, _, err = store.LoadSessionView(t.Context(), attendance.SessionID(id))
			if err != nil || view.Session.Status != attendance.StatusCompleted || string(view.Session.CancelReason) != reason || len(view.Responses) != 1 || attendance.MemberChoice(view.Responses, actor) != choice {
				t.Fatalf("closed: %+v, %v", view, err)
			}
			var retired string
			err = db.QueryRowContext(t.Context(), "SELECT cancel_reason FROM public.discord_notifications WHERE id=$1 AND status='CANCELLED' AND terminal_at=$2", id+":ask", now).Scan(&retired)
			if err != nil || retired != noticeReason {
				t.Fatalf("retired recruitment: %s, %v", retired, err)
			}
			if due, err := store.ProcessDue(t.Context(), now.AddDate(0, 0, 1), testRoster()); err != nil || len(due.DirtySessionIDs) != 0 {
				t.Fatalf("due after closure: %+v, %v", due, err)
			}
			var sessions, events int
			err = db.QueryRowContext(t.Context(), "SELECT (SELECT count(*) FROM public.sessions), (SELECT count(*) FROM public.held_events)").Scan(&sessions, &events)
			if err != nil || sessions != 2 || events != 0 || len(snapshotNotifications(t, db)) != 2 {
				t.Fatalf("after closure: sessions %d, held events %d, %v", sessions, events, err)
			}
			if out, err := store.Ask(t.Context(), now, testChannelID); err != nil || out.Kind != attendance.OutcomeRejectedConflict {
				t.Fatalf("same day after closure: %+v, %v", out, err)
			}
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
