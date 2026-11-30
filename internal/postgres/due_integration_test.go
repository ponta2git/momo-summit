package postgres

import (
	"database/sql"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func askingWithAnswers(t *testing.T, db *sql.DB, count int) string {
	t.Helper()
	at := nov2026(26, 21, 29)
	id := insertSessionFixture(t, db, sessionFixture{
		status: attendance.StatusAsking, date: "2026-11-26", askMessageID: testAskMessageID, createdAt: at,
	})
	roster := testRoster()
	members := insertRosterMembers(t, db, roster)
	for _, member := range roster.Members[:count] {
		insertResponse(t, db, id, members[member.UserID], attendance.ChoiceT2200, at)
	}
	return id
}

func TestDueEventLifecycle(t *testing.T) {
	t.Parallel()
	deadline := nov2026(26, 21, 30)
	reminder := nov2026(26, 21, 45)
	start := nov2026(26, 22, 0)
	for _, tc := range []struct {
		name         string
		decision     time.Time
		completion   time.Time // zero when the decision immediately records the event
		sendReminder bool
	}{
		{"deadline then on-time reminder", deadline, reminder, true},
		{"ten minutes to reminder", reminder.Add(-10 * time.Minute), start.Add(-time.Microsecond), true},
		{"under ten minutes to reminder", reminder.Add(-10*time.Minute + time.Microsecond), time.Time{}, false},
		{"asking recovered next day", start.AddDate(0, 0, 1), time.Time{}, false},
		{"decided recovered at start", deadline, start, false},
		{"decided recovered after start", deadline, start.Add(time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, db := newIntegrationStore(t)
			id := askingWithAnswers(t, db, 4)
			roster := testRoster()
			checkDue := func(now time.Time, changed bool) {
				t.Helper()
				got, err := store.ProcessDue(t.Context(), now.UTC(), roster)
				var want []attendance.SessionID
				if changed {
					want = []attendance.SessionID{attendance.SessionID(id)}
				}
				if err != nil || !slices.Equal(got.DirtySessionIDs, want) {
					t.Fatalf("ProcessDue(%v) = %+v, %v; want dirty %v", now, got, err, want)
				}
			}
			checkDue(deadline.Add(-time.Microsecond), false)
			checkDue(tc.decision, true)
			checkDue(tc.decision, false)
			completed := tc.decision
			if !tc.completion.IsZero() {
				view, ok, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
				var events int
				if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM public.held_events").Scan(&events); err != nil {
					t.Fatal(err)
				}
				s := view.Session
				if err != nil || !ok || s.Status != attendance.StatusDecided || s.ReminderSentAt != nil || events != 0 ||
					s.ReminderAt == nil || !s.ReminderAt.Equal(reminder) || s.DecidedStartAt == nil || !s.DecidedStartAt.Equal(start) {
					t.Fatalf("decision: %+v, events %d, %v", s, events, err)
				}
				// Even after restart, history comes from the frozen responses.
				roster = attendance.Roster{}
				checkDue(reminder.Add(-time.Microsecond), false)
				completed = tc.completion
				checkDue(completed, true)
			}
			checkDue(completed, false)
			view, ok, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
			if err != nil || !ok || view.Session.Status != attendance.StatusCompleted || view.Session.ReminderSentAt == nil ||
				!view.Session.ReminderSentAt.Equal(completed) || view.Session.CancelReason != attendance.CancelReasonNone {
				t.Fatalf("completed session: %+v, %v", view.Session, err)
			}
			var eventDate string
			var eventStart, created time.Time
			var sameID bool
			var participants string
			err = db.QueryRowContext(t.Context(), `
SELECT e.held_date_iso::text, e.start_at, e.created_at, e.legacy_id = e.id::text,
       string_agg(m.user_id, ',' ORDER BY m.user_id)
 FROM public.held_events e JOIN public.held_event_participants p ON p.held_event_id=e.id
 JOIN public.members m ON m.id=p.member_id WHERE e.session_id=$1::uuid
 GROUP BY e.id`, id).Scan(&eventDate, &eventStart, &created, &sameID, &participants)
			if err != nil || eventDate != "2026-11-26" || !eventStart.Equal(start) || !created.Equal(completed) || !sameID ||
				participants != strings.Join(testRoster().UserIDs(), ",") {
				t.Fatalf("event = %s, %s, %s, %t, %s, %v", eventDate, eventStart, created, sameID, participants, err)
			}
			var decisions, reminders, total int
			err = db.QueryRowContext(t.Context(), `
SELECT count(*) FILTER (WHERE dedupe_key=$1 AND status='PENDING'),
       count(*) FILTER (WHERE dedupe_key=$2 AND status='PENDING'), count(*)
 FROM public.discord_notifications`, id+":decided", id+":reminder").Scan(&decisions, &reminders, &total)
			wantReminders := 0
			if tc.sendReminder {
				wantReminders = 1
			}
			if err != nil || decisions != 1 || reminders != wantReminders || total != 1+wantReminders {
				t.Fatalf("notices: decided %d reminder %d total %d, %v", decisions, reminders, total, err)
			}
		})
	}
}

func TestDeadlineClosesOnlyUnsentAsk(t *testing.T) {
	t.Parallel()
	now := nov2026(26, 21, 30)
	for _, tc := range []struct {
		name string
		row  notificationFixture
	}{
		{"attendance PENDING", notificationFixture{family: "attendance", status: "PENDING"}},
		{"attendance FAILED", notificationFixture{family: "attendance", status: "FAILED"}},
		{"attendance FAILED purged", notificationFixture{family: "attendance", status: "FAILED", purged: true}},
		{"attendance DELIVERED", notificationFixture{family: "attendance", status: "DELIVERED"}},
		{"result PENDING", notificationFixture{family: "result", status: "PENDING"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, db := newIntegrationStore(t)
			id := askingWithAnswers(t, db, 3)
			const legacy = "11111111-2222-4333-8444-555555555555"
			mustExec(t, db, "UPDATE public.sessions SET legacy_id=$1, source='legacy'", legacy)
			row := tc.row
			row.id, row.createdAt = legacy+":ask", now.Add(-time.Hour)
			insertNotification(t, db, row)
			insertNotification(t, db, notificationFixture{id: id + ":ask", family: "attendance", status: "PENDING", createdAt: row.createdAt})
			before := snapshotNotifications(t, db)
			out, err := store.ProcessDue(t.Context(), now, testRoster())
			if err != nil || !slices.Equal(out.DirtySessionIDs, []attendance.SessionID{attendance.SessionID(id)}) {
				t.Fatalf("ProcessDue: %+v, %v", out, err)
			}
			view, ok, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
			if err != nil || !ok || view.Session.Status != attendance.StatusCompleted || view.Session.CancelReason != attendance.CancelReasonDeadlineUnanswered ||
				view.Session.ReminderAt != nil || view.Session.ReminderSentAt != nil || view.Session.DecidedStartAt != nil {
				t.Fatalf("unanswered: %+v, %v", view.Session, err)
			}
			var eventCount, notices int
			err = db.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM public.held_events), count(*) FROM public.discord_notifications
 WHERE family='attendance' AND dedupe_key=$1 AND status='PENDING'`, legacy+":cancelled").Scan(&eventCount, &notices)
			if err != nil || eventCount != 0 || notices != 1 {
				t.Fatalf("unanswered created %d events and %d cancellation notices, %v", eventCount, notices, err)
			}
			after := snapshotNotifications(t, db)
			if row.family == "attendance" && !row.purged && (row.status == "PENDING" || row.status == "FAILED") {
				var reason string
				var at time.Time
				err := db.QueryRowContext(t.Context(), "SELECT cancel_reason, terminal_at FROM public.discord_notifications WHERE id=$1 AND status='CANCELLED'", row.id).Scan(&reason, &at)
				if err != nil || reason != "session_closed" || !at.Equal(now) {
					t.Fatalf("cancelled ask = %s, %v, %v", reason, at, err)
				}
				delete(before, row.id)
			}
			for key, prev := range before {
				if after[key] != prev {
					t.Fatalf("unrelated notification %s changed", key)
				}
			}
		})
	}
}

func TestDueRollsBackWithMandatoryNotice(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	id := askingWithAnswers(t, db, 4)
	now := nov2026(26, 21, 36)
	insertNotification(t, db, notificationFixture{id: id + ":ask", family: "attendance", status: "FAILED", createdAt: now.Add(-time.Hour)})
	before := snapshotNotifications(t, db)
	mustExec(t, db, "ALTER TABLE public.discord_notifications ADD CONSTRAINT test_block CHECK (payload->>'kind' <> 'decided')")
	if _, err := store.ProcessDue(t.Context(), now, testRoster()); err == nil {
		t.Fatal("expected decision notice failure")
	}
	view, _, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
	var events int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM public.held_events").Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err != nil || view.Session.Status != attendance.StatusAsking || events != 0 || !maps.Equal(before, snapshotNotifications(t, db)) {
		t.Fatalf("partial commit: %+v, events %d, %v", view.Session, events, err)
	}
	mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
	if out, err := store.ProcessDue(t.Context(), now, testRoster()); err != nil || len(out.DirtySessionIDs) != 1 {
		t.Fatalf("retry = %+v, %v", out, err)
	}
}

func TestLastAnswerRacesTwoDeadlineTimers(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	id := askingWithAnswers(t, db, 3)
	roster := testRoster()
	now := nov2026(26, 21, 30)
	start := make(chan struct{})
	timers := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := store.ProcessDue(t.Context(), now, roster)
			timers <- err
		}()
	}
	close(start)
	out, err := store.Answer(t.Context(), now.Add(-time.Microsecond), attendance.AnswerInput{
		SessionLegacyID: id, MessageID: testAskMessageID, Actor: roster.Members[3].UserID, Choice: attendance.ChoiceT2330,
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-timers; err != nil {
			t.Fatal(err)
		}
	}
	view, _, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
	if err != nil {
		t.Fatal(err)
	}
	if out.Kind == attendance.OutcomeAccepted {
		startAt := nov2026(26, 23, 30)
		if view.Session.Status != attendance.StatusDecided || view.Session.DecidedStartAt == nil || !view.Session.DecidedStartAt.Equal(startAt) || len(view.Responses) != 4 {
			t.Fatalf("accepted answer missing from decision: %+v", view)
		}
	} else if out.Kind != attendance.OutcomeRejectedNotActive || view.Session.CancelReason != attendance.CancelReasonDeadlineUnanswered || len(view.Responses) != 3 {
		t.Fatalf("unexpected late answer: %+v, session %+v", out, view)
	}
	if n := len(snapshotNotifications(t, db)); n != 1 {
		t.Fatalf("two timers created %d notices", n)
	}
}
