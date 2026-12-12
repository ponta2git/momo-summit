package postgres

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/fieldtest"
	"momo-summit/internal/postgres/pgtest"
)

const (
	testChannelID   = "223456789012345678"
	testPayloadJSON = `{"kind":"ask"}`
)

var testPayloadHash = strings.Repeat("a", 64)

// newIntegrationStore returns a Store on a fresh momo-db database and a
// separate handle for arranging and inspecting rows.
func newIntegrationStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	dbURL := pgtest.NewDatabase(t)
	store, err := Open(dbURL, Options{
		MaxOpenConns:     4,
		MaxIdleConns:     2,
		ConnMaxIdle:      time.Minute,
		ReadConcurrency:  2,
		ConnectTimeout:   5 * time.Second,
		StatementTimeout: 5 * time.Second,
		LockTimeout:      2 * time.Second,
		IdleInTxTimeout:  5 * time.Second,
		PeekTimeout:      5 * time.Second,
		TxTimeout:        15 * time.Second,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, pgtest.Open(t, dbURL)
}

func testRoster() attendance.Roster {
	return attendance.Roster{Members: []attendance.Member{
		{UserID: "323456789012345678", DisplayName: "メンバーA", Index: 0},
		{UserID: "423456789012345678", DisplayName: "メンバーB", Index: 1},
		{UserID: "523456789012345678", DisplayName: "メンバーC", Index: 2},
		{UserID: "623456789012345678", DisplayName: "メンバーD", Index: 3},
	}}
}

// assertResult fails unless a store call succeeded and returned exactly
// want, compared field by field.
func assertResult[T any](t *testing.T, what string, got T, err error, want T) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	fieldtest.Assert(t, what, got, want)
}

// outcome is the command outcome of kind that redraws the dirty sessions:
// an accepted answer, absence or cancellation names its session, and every
// other outcome names none.
func outcome(kind attendance.OutcomeKind, dirty ...attendance.SessionID) attendance.CommandOutcome {
	return attendance.CommandOutcome{Kind: kind, DirtySessionIDs: dirty}
}

// mustDate parses a YYYY-MM-DD literal that the test knows to be valid.
func mustDate(t *testing.T, s string) attendance.Date {
	t.Helper()
	d, err := attendance.ParseDate(s)
	if err != nil {
		t.Fatalf("ParseDate(%q): %v", s, err)
	}
	return d
}

// mustWeekKey parses a YYYY-Www literal that the test knows to be valid.
func mustWeekKey(t *testing.T, s string) attendance.WeekKey {
	t.Helper()
	w, err := attendance.ParseWeekKey(s)
	if err != nil {
		t.Fatalf("ParseWeekKey(%q): %v", s, err)
	}
	return w
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("exec fixture: %v", err)
	}
}

type notificationFixture struct {
	id           string
	family       string
	status       string
	attemptCount int
	retryCycle   int
	lastError    string
	cancelReason string
	purged       bool
	createdAt    time.Time
	// nextAttemptAt defaults to createdAt.
	nextAttemptAt time.Time
}

func insertNotification(t *testing.T, db *sql.DB, n notificationFixture) {
	t.Helper()
	kind := "send_message"
	if n.family == "result" {
		kind = "ocr_completed"
	}
	payload := sql.NullString{String: testPayloadJSON, Valid: !n.purged}
	var terminalAt, purgedAt *time.Time
	switch n.status {
	case "DELIVERED", "FAILED", "CANCELLED":
		at := n.createdAt.Add(time.Minute)
		terminalAt = &at
	}
	if n.purged {
		at := n.createdAt.Add(2 * time.Minute)
		purgedAt = &at
	}
	nextAttemptAt := n.createdAt
	if !n.nextAttemptAt.IsZero() {
		nextAttemptAt = n.nextAttemptAt
	}
	mustExec(t, db, `
INSERT INTO public.discord_notifications (
  id, family, kind, dedupe_key, payload, payload_hash, status, attempt_count, retry_cycle,
  last_error, cancel_reason, next_attempt_at,
  terminal_at, purged_at, created_at, updated_at)
VALUES ($1::text, $2::text, $3::text, $1::text, $4::jsonb, $5::text, $6::text, $7::integer, $8::integer,
  $9::text, $10::text, $11::timestamptz, $12::timestamptz, $13::timestamptz, $14::timestamptz, $14::timestamptz)`,
		n.id, n.family, kind, payload, testPayloadHash, n.status, n.attemptCount, n.retryCycle,
		nullText(n.lastError), nullText(n.cancelReason), nextAttemptAt, terminalAt, purgedAt, n.createdAt)
}

func nullText(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}
