package postgres

import (
	"cmp"
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"momo-summit/internal/attendance"
	"momo-summit/internal/fieldtest"
)

const testAskMessageID = "723456789012345678"

type sessionFixture struct {
	source         attendance.Source // manual when empty
	parentID       string
	status         attendance.Status
	date           string
	cancelReason   attendance.CancelReason
	askMessageID   string
	decidedStartAt *time.Time
	reminderAt     *time.Time
	createdAt      time.Time
}

// insertSessionFixture inserts a session whose id and legacy_id are a new
// UUID, as the bot creates them, and returns that id.
func insertSessionFixture(t *testing.T, db *sql.DB, f sessionFixture) string {
	t.Helper()
	date, err := attendance.ParseDate(f.date)
	if err != nil {
		t.Fatalf("parse fixture date %q: %v", f.date, err)
	}
	source := cmp.Or(f.source, attendance.SourceManual)
	postponeCount := 0
	if source == attendance.SourcePostponed {
		postponeCount = 1
	}
	id := uuid.NewString()
	mustExec(t, db, `
INSERT INTO public.sessions (
  id, legacy_id, week_key, candidate_date_iso, source, parent_session_id, postpone_count, status,
  cancel_reason, channel_id, ask_message_id, deadline_at, decided_start_at, reminder_at, created_at, updated_at)
VALUES ($1::uuid, $1::text, $2::text, $3::date, $4::text, $5::uuid, $6::integer, $7::text,
  $8::text, $9::text, $10::text, $11::timestamptz, $12::timestamptz, $13::timestamptz, $14::timestamptz, $14::timestamptz)`,
		id, attendance.WeekKeyFromTime(date.AtTime(attendance.AskHour, 0)).String(), date.String(), string(source),
		sql.NullString{String: f.parentID, Valid: f.parentID != ""}, postponeCount, string(f.status),
		nullText(string(f.cancelReason)), testChannelID, nullText(f.askMessageID), attendance.DeadlineOf(date),
		f.decidedStartAt, f.reminderAt, f.createdAt)
	return id
}

// loaded returns the session the store must load for the row f inserted
// under id: what f sets, with the week, deadline and postponement count the
// fixture derives, and every other field zero.
func (f sessionFixture) loaded(t *testing.T, id string) attendance.Session {
	t.Helper()
	date, err := attendance.ParseDate(f.date)
	if err != nil {
		t.Fatalf("parse fixture date %q: %v", f.date, err)
	}
	s := attendance.Session{
		ID: attendance.SessionID(id), LegacyID: id, WeekKey: attendance.WeekKeyFromTime(date.AtTime(attendance.AskHour, 0)),
		CandidateDate: date, Source: cmp.Or(f.source, attendance.SourceManual), ParentSessionID: attendance.SessionID(f.parentID),
		Status: f.status, CancelReason: f.cancelReason, ChannelID: testChannelID, AskMessageID: f.askMessageID,
		DeadlineAt: attendance.DeadlineOf(date), DecidedStartAt: f.decidedStartAt, ReminderAt: f.reminderAt,
	}
	if s.Source == attendance.SourcePostponed {
		s.PostponeCount = 1
	}
	return s
}

// insertRosterMembers stores the roster and returns member UUIDs by user ID.
func insertRosterMembers(t *testing.T, db *sql.DB, roster attendance.Roster) map[attendance.MemberID]string {
	t.Helper()
	ids := make(map[attendance.MemberID]string, len(roster.Members))
	for _, m := range roster.Members {
		id := uuid.NewString()
		mustExec(t, db, `
INSERT INTO public.members (id, legacy_id, user_id, display_name) VALUES ($1::uuid, $1::text, $2::text, $3::text)`,
			id, string(m.UserID), m.DisplayName)
		ids[m.UserID] = id
	}
	return ids
}

func insertResponse(t *testing.T, db *sql.DB, sessionID, memberID string, choice attendance.Choice, answeredAt time.Time) {
	t.Helper()
	mustExec(t, db, `
INSERT INTO public.responses (id, legacy_id, session_id, member_id, choice, answered_at)
VALUES ($1::uuid, $1::text, $2::uuid, $3::uuid, $4::text, $5::timestamptz)`,
		uuid.NewString(), sessionID, memberID, string(choice), answeredAt)
}

func insertWeeklySchedule(t *testing.T, db *sql.DB, week, autoSessionID string, disabledAt *time.Time, disabledBy string) {
	t.Helper()
	mustExec(t, db, `
INSERT INTO public.weekly_ask_schedules (week_key, auto_session_id, disabled_at, disabled_by)
VALUES ($1::text, $2::uuid, $3::timestamptz, $4::text)`,
		week, sql.NullString{String: autoSessionID, Valid: autoSessionID != ""}, disabledAt, nullText(disabledBy))
}

func nov2026(day, hour, minute int) time.Time {
	return time.Date(2026, time.November, day, hour, minute, 0, 0, attendance.JST)
}

func TestLoadStatusSnapshot(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	now := nov2026(27, 10, 0) // Friday of 2026-W48
	week := attendance.WeekKeyFromTime(now)
	stoppedAt := nov2026(24, 20, 0).Add(123456 * time.Microsecond)

	t.Run("nothing this week", func(t *testing.T) {
		t.Parallel()
		store, db := newIntegrationStore(t)
		// Last week's state is not this week's.
		insertSessionFixture(t, db, sessionFixture{status: attendance.StatusCompleted, date: "2026-11-20", createdAt: now.AddDate(0, 0, -7)})
		insertWeeklySchedule(t, db, "2026-W47", "", &stoppedAt, string(roster.Members[0].UserID))

		snap, err := store.LoadStatusSnapshot(t.Context(), week)
		if err != nil {
			t.Fatalf("LoadStatusSnapshot: %v", err)
		}
		fieldtest.Assert(t, "snapshot", snap, attendance.StatusSnapshot{Week: week})
	})

	for name, actor := range map[string]attendance.MemberID{"stopped by a member": roster.Members[1].UserID, "stopped without an actor": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, db := newIntegrationStore(t)
			insertWeeklySchedule(t, db, week.String(), "", &stoppedAt, string(actor))

			snap, err := store.LoadStatusSnapshot(t.Context(), week)
			if err != nil {
				t.Fatalf("LoadStatusSnapshot: %v", err)
			}
			fieldtest.Assert(t, "snapshot", snap, attendance.StatusSnapshot{
				Week:           week,
				WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, DisabledAt: &stoppedAt, DisabledBy: actor},
			})
		})
	}

	t.Run("created weekly ask in progress", func(t *testing.T) {
		t.Parallel()
		store, db := newIntegrationStore(t)
		members := insertRosterMembers(t, db, roster)
		fixture := sessionFixture{
			source: attendance.SourceWeeklyAuto, status: attendance.StatusAsking, date: "2026-11-27",
			askMessageID: testAskMessageID, createdAt: nov2026(27, 8, 0),
		}
		id := insertSessionFixture(t, db, fixture)
		insertWeeklySchedule(t, db, week.String(), id, nil, "")
		answeredB := nov2026(27, 9, 15).Add(654321 * time.Microsecond)
		answeredA := nov2026(27, 9, 30)
		insertResponse(t, db, id, members[roster.Members[1].UserID], attendance.ChoiceAbsent, answeredB)
		insertResponse(t, db, id, members[roster.Members[0].UserID], attendance.ChoiceT2230, answeredA)

		snap, err := store.LoadStatusSnapshot(t.Context(), week)
		if err != nil {
			t.Fatalf("LoadStatusSnapshot: %v", err)
		}
		// Responses come ordered by user ID, not by when they were given.
		fieldtest.Assert(t, "snapshot", snap, attendance.StatusSnapshot{
			Week:           week,
			WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: attendance.SessionID(id)},
			ActiveSession: &attendance.SessionView{
				Session: fixture.loaded(t, id),
				Responses: []attendance.Response{
					{MemberID: roster.Members[0].UserID, Choice: attendance.ChoiceT2230, AnsweredAt: answeredA},
					{MemberID: roster.Members[1].UserID, Choice: attendance.ChoiceAbsent, AnsweredAt: answeredB},
				},
			},
		})
	})

	t.Run("decided manual session", func(t *testing.T) {
		t.Parallel()
		store, db := newIntegrationStore(t)
		start := nov2026(26, 23, 0)
		reminder := start.Add(-attendance.ReminderLead)
		insertSessionFixture(t, db, sessionFixture{status: attendance.StatusCompleted, date: "2026-11-25", createdAt: now.AddDate(0, 0, -2)})
		fixture := sessionFixture{
			status: attendance.StatusDecided, date: "2026-11-26", askMessageID: testAskMessageID,
			decidedStartAt: &start, reminderAt: &reminder, createdAt: now.AddDate(0, 0, -1),
		}
		id := insertSessionFixture(t, db, fixture)

		snap, err := store.LoadStatusSnapshot(t.Context(), week)
		if err != nil {
			t.Fatalf("LoadStatusSnapshot: %v", err)
		}
		fieldtest.Assert(t, "snapshot", snap, attendance.StatusSnapshot{
			Week:          week,
			ActiveSession: &attendance.SessionView{Session: fixture.loaded(t, id)},
		})
	})
}

func TestLoadSessionView(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	roster := testRoster()
	members := insertRosterMembers(t, db, roster)
	friday := nov2026(27, 8, 0)

	parent := sessionFixture{
		source: attendance.SourceWeeklyAuto, status: attendance.StatusPostponed, date: "2026-11-27",
		cancelReason: attendance.CancelReasonAbsent, askMessageID: "623456789012345678", createdAt: friday,
	}
	parentID := insertSessionFixture(t, db, parent)
	child := sessionFixture{
		source: attendance.SourcePostponed, parentID: parentID, status: attendance.StatusAsking, date: "2026-11-28",
		askMessageID: testAskMessageID, createdAt: friday.Add(3 * time.Hour),
	}
	childID := insertSessionFixture(t, db, child)
	answeredAt := nov2026(28, 9, 0)
	insertResponse(t, db, childID, members[roster.Members[2].UserID], attendance.ChoiceT2330, answeredAt)

	view, found, err := store.LoadSessionView(t.Context(), attendance.SessionID(childID))
	if err != nil || !found {
		t.Fatalf("LoadSessionView = found %v, err %v", found, err)
	}
	// The test database's TimeZone is neither UTC nor JST, so the date and
	// the deadline must not shift, and times come back in JST.
	fieldtest.Assert(t, "child", view, attendance.SessionView{
		Session:   child.loaded(t, childID),
		Responses: []attendance.Response{{MemberID: roster.Members[2].UserID, Choice: attendance.ChoiceT2330, AnsweredAt: answeredAt}},
	})
	if loc := view.Session.DeadlineAt.Location(); loc != attendance.JST {
		t.Errorf("deadline location = %v, want JST", loc)
	}
	if loc := view.Responses[0].AnsweredAt.Location(); loc != attendance.JST {
		t.Errorf("answer time location = %v, want JST", loc)
	}

	parentView, found, err := store.LoadSessionView(t.Context(), attendance.SessionID(parentID))
	if err != nil || !found {
		t.Fatalf("LoadSessionView(parent) = found %v, err %v", found, err)
	}
	fieldtest.Assert(t, "parent", parentView, attendance.SessionView{Session: parent.loaded(t, parentID)})

	if _, found, err := store.LoadSessionView(t.Context(), attendance.SessionID(uuid.NewString())); err != nil || found {
		t.Errorf("LoadSessionView(unknown) = found %v, err %v; want not found", found, err)
	}
}

func TestLoadStartupRenderTargets(t *testing.T) {
	t.Parallel()
	friday := nov2026(27, 8, 0)

	tests := []struct {
		name    string
		arrange func(t *testing.T, db *sql.DB) []string
	}{
		{
			name:    "no sessions",
			arrange: func(*testing.T, *sql.DB) []string { return nil },
		},
		{
			name: "legacy sessions stay as the old bot left them",
			arrange: func(t *testing.T, db *sql.DB) []string {
				t.Helper()
				insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourceLegacy, status: attendance.StatusCompleted,
					date: "2026-11-20", askMessageID: testAskMessageID, createdAt: friday.AddDate(0, 0, -7),
				})
				return nil
			},
		},
		{
			name: "latest posted session only",
			arrange: func(t *testing.T, db *sql.DB) []string {
				t.Helper()
				insertSessionFixture(t, db, sessionFixture{
					status: attendance.StatusCompleted, date: "2026-11-24",
					askMessageID: "623456789012345678", createdAt: friday.AddDate(0, 0, -3),
				})
				latest := insertSessionFixture(t, db, sessionFixture{
					status: attendance.StatusAsking, date: "2026-11-25",
					askMessageID: testAskMessageID, createdAt: friday.AddDate(0, 0, -2),
				})
				insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourceLegacy, status: attendance.StatusCompleted,
					date: "2026-11-26", askMessageID: "523456789012345678", createdAt: friday.AddDate(0, 0, -1),
				})
				return []string{latest}
			},
		},
		{
			name: "postponed Saturday and its Friday",
			arrange: func(t *testing.T, db *sql.DB) []string {
				t.Helper()
				parent := insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourceWeeklyAuto, status: attendance.StatusPostponed,
					date: "2026-11-27", askMessageID: "623456789012345678", createdAt: friday,
				})
				child := insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourcePostponed, parentID: parent,
					status: attendance.StatusAsking, date: "2026-11-28", askMessageID: testAskMessageID, createdAt: friday.Add(time.Hour),
				})
				return []string{child, parent}
			},
		},
		{
			name: "legacy parent keeps its original message",
			arrange: func(t *testing.T, db *sql.DB) []string {
				t.Helper()
				parent := insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourceLegacy, status: attendance.StatusPostponed,
					date: "2026-11-27", askMessageID: "623456789012345678", createdAt: friday,
				})
				child := insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourcePostponed, parentID: parent, status: attendance.StatusAsking,
					date: "2026-11-28", askMessageID: testAskMessageID, createdAt: friday.Add(time.Hour),
				})
				return []string{child}
			},
		},
		{
			name: "Saturday not posted yet",
			arrange: func(t *testing.T, db *sql.DB) []string {
				t.Helper()
				parent := insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourceWeeklyAuto, status: attendance.StatusPostponed,
					date: "2026-11-27", askMessageID: "623456789012345678", createdAt: friday,
				})
				insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourcePostponed, parentID: parent,
					status: attendance.StatusAsking, date: "2026-11-28", createdAt: friday.Add(time.Hour),
				})
				return []string{parent}
			},
		},
		{
			name: "parent never posted",
			arrange: func(t *testing.T, db *sql.DB) []string {
				t.Helper()
				parent := insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourceWeeklyAuto, status: attendance.StatusPostponed,
					date: "2026-11-27", createdAt: friday,
				})
				child := insertSessionFixture(t, db, sessionFixture{
					source: attendance.SourcePostponed, parentID: parent,
					status: attendance.StatusAsking, date: "2026-11-28", askMessageID: testAskMessageID, createdAt: friday.Add(time.Hour),
				})
				return []string{child}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, db := newIntegrationStore(t)
			want := tc.arrange(t, db)

			got, err := store.LoadStartupRenderTargets(t.Context())
			if err != nil {
				t.Fatalf("LoadStartupRenderTargets: %v", err)
			}
			gotIDs := make([]string, len(got))
			for i, id := range got {
				gotIDs[i] = string(id)
			}
			if !slices.Equal(gotIDs, want) {
				t.Errorf("targets = %v, want %v", gotIDs, want)
			}
		})
	}
}

func TestNextWake(t *testing.T) {
	t.Parallel()
	now := nov2026(25, 12, 0) // Wednesday
	nextFriday := nov2026(27, 8, 0)
	pending := func(id string, createdAt, nextAttemptAt time.Time) notificationFixture {
		return notificationFixture{id: id, family: "attendance", status: "PENDING", createdAt: createdAt, nextAttemptAt: nextAttemptAt}
	}

	tests := []struct {
		name    string
		arrange func(t *testing.T, db *sql.DB)
		want    time.Time
	}{
		{
			name:    "nothing to do until Friday",
			arrange: func(*testing.T, *sql.DB) {},
			want:    nextFriday,
		},
		{
			name: "head notification retry",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertNotification(t, db, pending("n1", now.Add(-time.Hour), now.Add(5*time.Minute)))
			},
			want: now.Add(5 * time.Minute),
		},
		{
			name: "overdue head notification",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertNotification(t, db, pending("n1", now.Add(-time.Hour), now.Add(-10*time.Minute)))
			},
			want: now.Add(-10 * time.Minute),
		},
		{
			name: "later notifications wait behind the head",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertNotification(t, db, pending("n1", now.Add(-time.Hour), now.Add(2*time.Hour)))
				insertNotification(t, db, pending("n2", now.Add(-time.Minute), now.Add(time.Minute)))
			},
			want: now.Add(2 * time.Hour),
		},
		{
			name: "notification ID breaks a creation time tie",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertNotification(t, db, pending("n2", now, now.Add(time.Minute)))
				insertNotification(t, db, pending("n1", now, now.Add(2*time.Hour)))
			},
			want: now.Add(2 * time.Hour),
		},
		{
			name: "other families and finished notifications are ignored",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				soon := now.Add(time.Minute)
				insertNotification(t, db, notificationFixture{id: "r1", family: "result", status: "PENDING", createdAt: now.Add(-time.Hour), nextAttemptAt: soon})
				for _, status := range []string{"DELIVERED", "FAILED", "CANCELLED"} {
					insertNotification(t, db, notificationFixture{id: "a-" + status, family: "attendance", status: status, createdAt: now.Add(-time.Hour), nextAttemptAt: soon})
				}
				insertSessionFixture(t, db, sessionFixture{status: attendance.StatusCompleted, date: "2026-11-25", createdAt: now.Add(-time.Hour)})
			},
			want: nextFriday,
		},
		{
			name: "asking deadline",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertSessionFixture(t, db, sessionFixture{status: attendance.StatusAsking, date: "2026-11-26", createdAt: now.Add(-time.Hour)})
				insertNotification(t, db, pending("n1", now.Add(-time.Hour), nov2026(26, 22, 0)))
			},
			want: nov2026(26, 21, 30),
		},
		{
			name: "decided reminder rather than the passed deadline",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				start := nov2026(25, 23, 0)
				insertSessionFixture(t, db, sessionFixture{
					status: attendance.StatusDecided, date: "2026-11-25",
					decidedStartAt: &start, reminderAt: new(start.Add(-attendance.ReminderLead)), createdAt: now.Add(-time.Hour),
				})
			},
			want: nov2026(25, 22, 45),
		},
		{
			name: "Friday before a later retry",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertNotification(t, db, pending("n1", now.Add(-time.Hour), nextFriday.Add(time.Hour)))
			},
			want: nextFriday,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, db := newIntegrationStore(t)
			tc.arrange(t, db)

			work, err := store.LoadWorkSchedule(t.Context())
			if err != nil {
				t.Fatalf("LoadWorkSchedule: %v", err)
			}
			got := work.NextWake(now)
			if !got.Equal(tc.want) || got.Location() != attendance.JST {
				t.Errorf("NextWake = %v, want %v in JST", got, tc.want)
			}
		})
	}
}
