package postgres

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

type memberRow struct {
	id, legacyID, displayName string
	createdAt                 time.Time
}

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
		if err := rows.Scan(&userID, &m.id, &m.legacyID, &m.displayName, &m.createdAt); err != nil {
			t.Fatalf("scan member: %v", err)
		}
		out[userID] = m
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate members: %v", err)
	}
	return out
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
	if err != nil {
		t.Fatalf("first RecoverStartup: %v", err)
	}
	if got.MembersAdded != 3 || got.MembersRenamed != 1 || got.RecoveredFailedCount != 0 {
		t.Fatalf("first RecoverStartup = %+v, want 3 added, 1 renamed", got)
	}

	first := loadMembers(t, db)
	if len(first) != 5 {
		t.Fatalf("members = %d rows, want 5", len(first))
	}
	wantExisting := memberRow{id: "11111111-1111-4111-8111-111111111111", legacyID: "member-a", displayName: "メンバーA", createdAt: seededAt}
	if m := first["323456789012345678"]; m.id != wantExisting.id || m.legacyID != wantExisting.legacyID ||
		m.displayName != wantExisting.displayName || !m.createdAt.Equal(seededAt) {
		t.Errorf("existing member = %+v, want %+v", m, wantExisting)
	}
	if m := first["923456789012345678"]; m.id != "99999999-9999-4999-8999-999999999999" ||
		m.legacyID != "member-z" || m.displayName != "過去メンバー" {
		t.Errorf("past member changed: %+v", m)
	}
	for _, member := range roster.Members[1:] {
		m, ok := first[string(member.UserID)]
		if !ok {
			t.Fatalf("member %d was not inserted", member.Index)
		}
		if m.legacyID != m.id || m.displayName != member.DisplayName || !m.createdAt.Equal(now) {
			t.Errorf("new member %d = %+v, want legacy_id = id, name %q, created_at %v",
				member.Index, m, member.DisplayName, now)
		}
	}

	// A second sync only follows the renamed member.
	roster.Members[2].DisplayName = "メンバーC改"
	got, err = store.RecoverStartup(t.Context(), roster, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("second RecoverStartup: %v", err)
	}
	if got.MembersAdded != 0 || got.MembersRenamed != 1 {
		t.Fatalf("second RecoverStartup = %+v, want 0 added, 1 renamed", got)
	}
	second := loadMembers(t, db)
	if len(second) != len(first) {
		t.Fatalf("members = %d rows after second sync, want %d", len(second), len(first))
	}
	for userID, before := range first {
		after := second[userID]
		if after.id != before.id || after.legacyID != before.legacyID || !after.createdAt.Equal(before.createdAt) {
			t.Errorf("member identity changed for %s: %+v -> %+v", userID, before, after)
		}
	}
	if name := second["523456789012345678"].displayName; name != "メンバーC改" {
		t.Errorf("renamed member display_name = %q", name)
	}

	got, err = store.RecoverStartup(t.Context(), roster, now.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("third RecoverStartup: %v", err)
	}
	if got.MembersAdded != 0 || got.MembersRenamed != 0 {
		t.Fatalf("unchanged RecoverStartup = %+v, want no member changes", got)
	}
}

func TestRecoverStartupRequeuesRecentFailedAttendanceNotifications(t *testing.T) {
	t.Parallel()
	store, db := newIntegrationStore(t)
	now := time.Date(2026, time.November, 27, 7, 0, 0, 0, attendance.JST)
	window := attendance.StartupFailedRecoveryWindow
	lastErr := "http_500"
	closed := string(attendance.NotificationCancelSessionClosed)

	requeued := []notificationFixture{
		{id: "n-recent", family: "attendance", status: "FAILED", attemptCount: 10, lastError: &lastErr, createdAt: now.Add(-time.Hour)},
		{id: "n-boundary", family: "attendance", status: "FAILED", attemptCount: 3, retryCycle: 2, lastError: &lastErr, createdAt: now.Add(-window)},
	}
	untouched := []notificationFixture{
		{id: "n-old", family: "attendance", status: "FAILED", attemptCount: 10, lastError: &lastErr, createdAt: now.Add(-window - time.Microsecond)},
		{id: "n-purged", family: "attendance", status: "FAILED", attemptCount: 10, purged: true, createdAt: now.Add(-time.Hour)},
		{id: "n-cancelled", family: "attendance", status: "CANCELLED", cancelReason: &closed, createdAt: now.Add(-time.Hour)},
		{id: "n-delivered", family: "attendance", status: "DELIVERED", attemptCount: 1, createdAt: now.Add(-time.Hour)},
		{id: "n-pending", family: "attendance", status: "PENDING", attemptCount: 2, lastError: &lastErr, createdAt: now.Add(-time.Hour)},
		{id: "n-result-failed", family: "result", status: "FAILED", attemptCount: 10, lastError: &lastErr, createdAt: now.Add(-time.Hour)},
	}
	for _, n := range append(append([]notificationFixture{}, requeued...), untouched...) {
		insertNotification(t, db, n)
	}
	before := snapshotNotifications(t, db)

	got, err := store.RecoverStartup(t.Context(), testRoster(), now)
	if err != nil {
		t.Fatalf("RecoverStartup: %v", err)
	}
	if got.RecoveredFailedCount != len(requeued) {
		t.Fatalf("RecoveredFailedCount = %d, want %d", got.RecoveredFailedCount, len(requeued))
	}

	after := snapshotNotifications(t, db)
	for _, n := range untouched {
		if before[n.id] != after[n.id] {
			t.Errorf("%s changed:\nbefore %s\nafter  %s", n.id, before[n.id], after[n.id])
		}
	}
	for _, n := range requeued {
		var (
			status                             string
			samePayload                        bool
			attemptCount, retryCycle           int
			lastError                          sql.NullString
			terminalAt                         sql.NullTime
			nextAttemptAt, updatedAt, createAt time.Time
		)
		err := db.QueryRowContext(t.Context(), `
SELECT status, attempt_count, retry_cycle, last_error, terminal_at, next_attempt_at, updated_at, created_at,
       payload = $2::jsonb
  FROM public.discord_notifications WHERE id = $1`, n.id, testPayloadJSON).Scan(
			&status, &attemptCount, &retryCycle, &lastError, &terminalAt, &nextAttemptAt, &updatedAt, &createAt, &samePayload)
		if err != nil {
			t.Fatalf("load %s: %v", n.id, err)
		}
		if status != "PENDING" || attemptCount != 0 || retryCycle != n.retryCycle+1 ||
			lastError.Valid || terminalAt.Valid || !nextAttemptAt.Equal(now) || !updatedAt.Equal(now) {
			t.Errorf("%s = status %s attempts %d cycle %d last_error %v terminal_at %v next %v updated %v; want PENDING 0 %d NULL NULL %v %v",
				n.id, status, attemptCount, retryCycle, lastError, terminalAt, nextAttemptAt, updatedAt, n.retryCycle+1, now, now)
		}
		if !createAt.Equal(n.createdAt) || !samePayload {
			t.Errorf("%s identity changed: created_at %v, payload kept %t", n.id, createAt, samePayload)
		}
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
