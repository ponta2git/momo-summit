package postgres

import (
	"database/sql"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/fieldtest"
)

// memberRow is a stored member's identity and name. Its fields are exported
// so fieldtest compares them one by one.
type memberRow struct {
	ID, LegacyID, DisplayName string
	CreatedAt                 time.Time
}

// loadMembers returns every stored member by user ID.
func loadMembers(t *testing.T, db *sql.DB) map[string]memberRow {
	t.Helper()
	rows, err := db.QueryContext(t.Context(),
		`SELECT user_id, id::text, legacy_id, display_name, created_at FROM public.members`)
	if err != nil {
		t.Fatalf("query members: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]memberRow{}
	for rows.Next() {
		var userID string
		var m memberRow
		if err := rows.Scan(&userID, &m.ID, &m.LegacyID, &m.DisplayName, &m.CreatedAt); err != nil {
			t.Fatalf("scan member: %v", err)
		}
		out[userID] = m
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate members: %v", err)
	}
	return out
}

// assertMembers fails unless the stored members are exactly want, by user
// ID and field by field.
func assertMembers(t *testing.T, what string, got, want map[string]memberRow) {
	t.Helper()
	if gotIDs, wantIDs := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("%s: user IDs = %v, want %v", what, gotIDs, wantIDs)
	}
	for userID, m := range want {
		fieldtest.Assert(t, what+": member "+userID, got[userID], m)
	}
}

func TestRecoverStartupSyncsMembersNonDestructively(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	now := time.Date(2026, time.November, 27, 7, 0, 0, 123456000, attendance.JST)
	seededAt := time.Date(2025, time.April, 1, 12, 0, 0, 0, attendance.JST)

	// A configured member and a past member migrated from the old bot keep
	// their non-UUID legacy IDs.
	mustExec(t, db, `
INSERT INTO public.members (id, legacy_id, user_id, display_name, created_at) VALUES
  ('11111111-1111-4111-8111-111111111111', 'member-a', '323456789012345678', '旧メンバーA', $1::timestamptz),
  ('99999999-9999-4999-8999-999999999999', 'member-z', '923456789012345678', '過去メンバー', $1::timestamptz)`,
		seededAt)

	roster := testRoster()
	got, err := store.RecoverStartup(t.Context(), roster, now)
	assertResult(t, "first RecoverStartup", got, err, attendance.StartupRecovery{MembersAdded: 3, MembersRenamed: 1})

	// The configured member is renamed in place and the past member stays.
	// New members get a fresh UUID that is also their legacy ID.
	first := loadMembers(t, db)
	want := map[string]memberRow{
		"323456789012345678": {ID: "11111111-1111-4111-8111-111111111111", LegacyID: "member-a", DisplayName: "メンバーA", CreatedAt: seededAt},
		"923456789012345678": {ID: "99999999-9999-4999-8999-999999999999", LegacyID: "member-z", DisplayName: "過去メンバー", CreatedAt: seededAt},
	}
	for _, member := range roster.Members[1:] {
		id := first[string(member.UserID)].ID
		want[string(member.UserID)] = memberRow{ID: id, LegacyID: id, DisplayName: member.DisplayName, CreatedAt: now}
	}
	assertMembers(t, "after the first sync", first, want)

	// A second sync only follows the renamed member.
	roster.Members[2].DisplayName = "メンバーC改"
	got, err = store.RecoverStartup(t.Context(), roster, now.Add(time.Hour))
	assertResult(t, "second RecoverStartup", got, err, attendance.StartupRecovery{MembersRenamed: 1})
	renamed := want[string(roster.Members[2].UserID)]
	renamed.DisplayName = "メンバーC改"
	want[string(roster.Members[2].UserID)] = renamed
	assertMembers(t, "after the second sync", loadMembers(t, db), want)

	got, err = store.RecoverStartup(t.Context(), roster, now.Add(2*time.Hour))
	assertResult(t, "unchanged RecoverStartup", got, err, attendance.StartupRecovery{})
	assertMembers(t, "after the unchanged sync", loadMembers(t, db), want)
}

func TestRecoverStartupRequeuesRecentFailedAttendanceNotifications(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	now := time.Date(2026, time.November, 27, 7, 0, 0, 0, attendance.JST)
	window := attendance.StartupFailedRecoveryWindow
	closed := string(attendance.NotificationCancelSessionClosed)

	requeued := []notificationFixture{
		{id: "n-recent", family: "attendance", status: "FAILED", attemptCount: 10, lastError: "http_500", createdAt: now.Add(-time.Hour)},
		{id: "n-boundary", family: "attendance", status: "FAILED", attemptCount: 3, retryCycle: 2, lastError: "http_500", createdAt: now.Add(-window)},
	}
	untouched := []notificationFixture{
		{id: "n-old", family: "attendance", status: "FAILED", attemptCount: 10, lastError: "http_500", createdAt: now.Add(-window - time.Microsecond)},
		{id: "n-purged", family: "attendance", status: "FAILED", attemptCount: 10, purged: true, createdAt: now.Add(-time.Hour)},
		{id: "n-cancelled", family: "attendance", status: "CANCELLED", cancelReason: closed, createdAt: now.Add(-time.Hour)},
		{id: "n-delivered", family: "attendance", status: "DELIVERED", attemptCount: 1, createdAt: now.Add(-time.Hour)},
		{id: "n-pending", family: "attendance", status: "PENDING", attemptCount: 2, lastError: "http_500", createdAt: now.Add(-time.Hour)},
		{id: "n-result-failed", family: "result", status: "FAILED", attemptCount: 10, lastError: "http_500", createdAt: now.Add(-time.Hour)},
	}
	for _, n := range slices.Concat(requeued, untouched) {
		insertNotification(t, db, n)
	}
	before := snapshotNotifications(t, db)

	got, err := store.RecoverStartup(t.Context(), testRoster(), now)
	assertResult(t, "RecoverStartup", got, err, attendance.StartupRecovery{MembersAdded: 4, RecoveredFailedCount: len(requeued)})

	after := snapshotNotifications(t, db)
	for _, n := range untouched {
		if before[n.id] != after[n.id] {
			t.Errorf("%s changed:\nbefore %s\nafter  %s", n.id, before[n.id], after[n.id])
		}
	}
	// A requeued notification starts a fresh retry cycle now, keeping its
	// payload and creation time.
	type requeueState struct {
		Status                              string
		AttemptCount, RetryCycle            int
		LastError                           sql.NullString
		TerminalAt                          sql.NullTime
		NextAttemptAt, UpdatedAt, CreatedAt time.Time
		SamePayload                         bool
	}
	for _, n := range requeued {
		var got requeueState
		err := db.QueryRowContext(t.Context(), `
SELECT status, attempt_count, retry_cycle, last_error, terminal_at, next_attempt_at, updated_at, created_at,
       payload = $2::jsonb
  FROM public.discord_notifications WHERE id = $1`, n.id, testPayloadJSON).Scan(
			&got.Status, &got.AttemptCount, &got.RetryCycle, &got.LastError, &got.TerminalAt,
			&got.NextAttemptAt, &got.UpdatedAt, &got.CreatedAt, &got.SamePayload)
		assertResult(t, "requeued "+n.id, got, err, requeueState{
			Status: "PENDING", RetryCycle: n.retryCycle + 1,
			NextAttemptAt: now, UpdatedAt: now, CreatedAt: n.createdAt, SamePayload: true,
		})
	}
}

// snapshotNotifications returns every notification row as JSON text by id.
func snapshotNotifications(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT id, to_jsonb(n)::text FROM public.discord_notifications AS n`)
	if err != nil {
		t.Fatalf("query notifications: %v", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var id, row string
		if err := rows.Scan(&id, &row); err != nil {
			t.Fatalf("scan notification: %v", err)
		}
		out[id] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate notifications: %v", err)
	}
	return out
}

func TestCheckCutoverResiduals(t *testing.T) {
	t.Parallel()
	deadline := time.Date(2026, time.November, 27, 21, 30, 0, 0, attendance.JST)
	createdAt := deadline.Add(-12 * time.Hour)

	tests := []struct {
		name    string
		arrange func(t *testing.T, db *sql.DB)
		wantErr bool
	}{
		{
			name: "current states only",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertSession(t, db, attendance.StatusCompleted, "2026-11-20", deadline.AddDate(0, 0, -7))
				insertSession(t, db, attendance.StatusAsking, "2026-11-27", deadline)
				insertNotification(t, db, notificationFixture{id: "pending", family: "attendance", status: "PENDING", createdAt: createdAt})
				insertNotification(t, db, notificationFixture{id: "failed", family: "attendance", status: "FAILED", createdAt: createdAt})
				insertNotification(t, db, notificationFixture{id: "result", family: "result", status: "IN_FLIGHT", createdAt: createdAt})
			},
		},
		{
			name: "postpone voting session",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertSession(t, db, "POSTPONE_VOTING", "2026-11-27", deadline)
			},
			wantErr: true,
		},
		{
			name: "legacy cancelled session",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertSession(t, db, "CANCELLED", "2026-11-27", deadline)
			},
			wantErr: true,
		},
		{
			name: "in-flight attendance notification",
			arrange: func(t *testing.T, db *sql.DB) {
				t.Helper()
				insertNotification(t, db, notificationFixture{id: "inflight", family: "attendance", status: "IN_FLIGHT", createdAt: createdAt})
			},
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, db := newIntegrationStore(t)
			tc.arrange(t, db)
			err := store.CheckCutoverResiduals(t.Context())
			if tc.wantErr {
				if !errors.Is(err, ErrPrecondition) {
					t.Fatalf("CheckCutoverResiduals = %v, want ErrPrecondition", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckCutoverResiduals = %v, want nil", err)
			}
		})
	}
}
