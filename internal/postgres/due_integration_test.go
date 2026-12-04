package postgres

import (
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/fieldtest"
)

// askingWithAnswers stores the roster and a manual ASKING session for
// 2026-11-26, posted as testAskMessageID, in which the first count members
// answered 22:00 at 21:29. It returns the session's ID and the view the store
// must load for it.
func askingWithAnswers(t *testing.T, db *sql.DB, count int) (string, attendance.SessionView) {
	t.Helper()
	at := nov2026(26, 21, 29)
	fixture := sessionFixture{status: attendance.StatusAsking, date: "2026-11-26", askMessageID: testAskMessageID, createdAt: at}
	id := insertSessionFixture(t, db, fixture)
	roster := testRoster()
	members := insertRosterMembers(t, db, roster)
	view := attendance.SessionView{Session: fixture.loaded(t, id)}
	for _, member := range roster.Members[:count] {
		insertResponse(t, db, id, members[member.UserID], attendance.ChoiceT2200, at)
		view.Responses = append(view.Responses, attendance.Response{MemberID: member.UserID, Choice: attendance.ChoiceT2200, AnsweredAt: at})
	}
	return id, view
}

// loadView loads the view of the session id, which must exist.
func loadView(t *testing.T, store *Store, id string) attendance.SessionView {
	t.Helper()
	view, found, err := store.LoadSessionView(t.Context(), attendance.SessionID(id))
	if err != nil || !found {
		t.Fatalf("LoadSessionView(%s) = found %t, %v", id, found, err)
	}
	return view
}

// heldEvents counts the recorded held events.
func heldEvents(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM public.held_events").Scan(&n); err != nil {
		t.Fatalf("count held events: %v", err)
	}
	return n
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
			id, asking := askingWithAnswers(t, db, 4)
			roster := testRoster()
			checkDue := func(now time.Time, changed bool) {
				t.Helper()
				got, err := store.ProcessDue(t.Context(), now.UTC(), roster)
				var want attendance.DueOutcome
				if changed {
					want.DirtySessionIDs = []attendance.SessionID{attendance.SessionID(id)}
				}
				assertResult(t, fmt.Sprintf("ProcessDue(%v)", now), got, err, want)
			}
			decided := asking
			decided.Session.Status, decided.Session.DecidedStartAt, decided.Session.ReminderAt = attendance.StatusDecided, &start, &reminder

			checkDue(deadline.Add(-time.Microsecond), false)
			checkDue(tc.decision, true)
			checkDue(tc.decision, false)
			completed := tc.decision
			if !tc.completion.IsZero() {
				fieldtest.Assert(t, "decided session", loadView(t, store, id), decided)
				if n := heldEvents(t, db); n != 0 {
					t.Fatalf("decision recorded %d held events, want none before the reminder", n)
				}
				// Even after restart, history comes from the frozen responses.
				roster = attendance.Roster{}
				checkDue(reminder.Add(-time.Microsecond), false)
				completed = tc.completion
				checkDue(completed, true)
			}
			checkDue(completed, false)
			done := decided
			done.Session.Status, done.Session.ReminderSentAt = attendance.StatusCompleted, &completed
			fieldtest.Assert(t, "completed session", loadView(t, store, id), done)
			var eventDate string
			var eventStart, created time.Time
			var sameID bool
			var participants string
			err := db.QueryRowContext(t.Context(), `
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
			id, asking := askingWithAnswers(t, db, 3)
			const legacy = "11111111-2222-4333-8444-555555555555"
			mustExec(t, db, "UPDATE public.sessions SET legacy_id=$1, source='legacy'", legacy)
			row := tc.row
			row.id, row.createdAt = legacy+":ask", now.Add(-time.Hour)
			insertNotification(t, db, row)
			insertNotification(t, db, notificationFixture{id: id + ":ask", family: "attendance", status: "PENDING", createdAt: row.createdAt})
			before := snapshotNotifications(t, db)
			out, err := store.ProcessDue(t.Context(), now, testRoster())
			assertResult(t, "ProcessDue", out, err, attendance.DueOutcome{DirtySessionIDs: []attendance.SessionID{attendance.SessionID(id)}})
			unanswered := asking
			unanswered.Session.LegacyID, unanswered.Session.Source = legacy, attendance.SourceLegacy
			unanswered.Session.Status, unanswered.Session.CancelReason = attendance.StatusCompleted, attendance.CancelReasonDeadlineUnanswered
			fieldtest.Assert(t, "unanswered session", loadView(t, store, id), unanswered)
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
	id, asking := askingWithAnswers(t, db, 4)
	now := nov2026(26, 21, 36)
	insertNotification(t, db, notificationFixture{id: id + ":ask", family: "attendance", status: "FAILED", createdAt: now.Add(-time.Hour)})
	before := snapshotNotifications(t, db)
	mustExec(t, db, "ALTER TABLE public.discord_notifications ADD CONSTRAINT test_block CHECK (payload->>'kind' <> 'decided')")
	if _, err := store.ProcessDue(t.Context(), now, testRoster()); err == nil {
		t.Fatal("expected decision notice failure")
	}
	fieldtest.Assert(t, "session after the failed decision", loadView(t, store, id), asking)
	if n := heldEvents(t, db); n != 0 || !maps.Equal(before, snapshotNotifications(t, db)) {
		t.Fatalf("failed decision left %d held events or changed the outbox", n)
	}
	mustExec(t, db, "ALTER TABLE public.discord_notifications DROP CONSTRAINT test_block")
	out, err := store.ProcessDue(t.Context(), now, testRoster())
	assertResult(t, "retry", out, err, attendance.DueOutcome{DirtySessionIDs: []attendance.SessionID{attendance.SessionID(id)}})
}

func TestLastAnswerRacesTwoDeadlineTimers(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	id, asking := askingWithAnswers(t, db, 3)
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
	answeredAt := now.Add(-time.Microsecond)
	out, err := store.Answer(t.Context(), answeredAt, attendance.AnswerInput{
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
	// Either the answer lands first and all four members decide 23:30, or
	// a timer closes the session as unanswered and the answer is refused.
	want := asking
	if out.Kind == attendance.OutcomeAccepted {
		fieldtest.Assert(t, "accepted last answer", out, outcome(attendance.OutcomeAccepted, attendance.SessionID(id)))
		startAt, reminderAt := nov2026(26, 23, 30), nov2026(26, 23, 15)
		want.Session.Status, want.Session.DecidedStartAt, want.Session.ReminderAt = attendance.StatusDecided, &startAt, &reminderAt
		want.Responses = append(slices.Clone(asking.Responses), attendance.Response{MemberID: roster.Members[3].UserID, Choice: attendance.ChoiceT2330, AnsweredAt: answeredAt})
	} else {
		fieldtest.Assert(t, "refused last answer", out, outcome(attendance.OutcomeRejectedNotActive))
		want.Session.Status, want.Session.CancelReason = attendance.StatusCompleted, attendance.CancelReasonDeadlineUnanswered
	}
	fieldtest.Assert(t, "session after the race", loadView(t, store, id), want)
	if n := len(snapshotNotifications(t, db)); n != 1 {
		t.Fatalf("two timers created %d notices", n)
	}
}
