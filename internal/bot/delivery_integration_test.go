package bot

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

type failingPost struct {
	fakeDiscord
	err error
}

func (d *failingPost) SendChannelMessage(_ context.Context, msg discord.Message) (string, error) {
	d.record("post", msg)
	return "", d.err
}

func TestOutboxHeadFailureAndProgress(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		first       *discord.Error
		payload     string
		maxAttempts int
	}{
		{name: "429 then reaches limit", first: &discord.Error{Kind: discord.ErrorKindRateLimited, HTTPStatus: http.StatusTooManyRequests, RetryAfter: time.Minute}, maxAttempts: 2},
		{name: "503 then reaches limit", first: &discord.Error{Kind: discord.ErrorKindTransient, HTTPStatus: http.StatusServiceUnavailable}, maxAttempts: 2},
		{name: "forbidden", first: &discord.Error{Kind: discord.ErrorKindPermanent, HTTPStatus: http.StatusForbidden}, maxAttempts: 10},
		{name: "undecodable payload", payload: `["bad"]`, maxAttempts: 10},
		{name: "missing candidate date", payload: `{"kind":"ask","session_id":"11111111-2222-4333-8444-555555555555"}`, maxAttempts: 10},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store, db := integrationStore(t)
			now := testNow
			if out, err := store.Ask(ctx, now, testChannelID); err != nil || out.Kind != attendance.OutcomeAccepted {
				t.Fatalf("ask: %+v, %v", out, err)
			}
			work, err := store.LoadWorkSchedule(ctx)
			if err != nil || work.Head == nil {
				t.Fatalf("missing head: %v", err)
			}
			id := work.Head.ID
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("UPDATE public.discord_notifications SET max_attempts = $1 WHERE id = $2", tc.maxAttempts, id)
			if tc.payload != "" {
				exec("UPDATE public.discord_notifications SET payload = $1::jsonb WHERE id = $2", tc.payload, id)
			}
			// Same creation time: 'zz' follows the UUID, and '00' would be
			// first if a query leaked across the family boundary.
			exec(`INSERT INTO public.discord_notifications (id, family, kind, dedupe_key, payload, payload_hash, next_attempt_at, created_at)
SELECT n.id, n.family, n.kind, n.id, '{}'::jsonb, repeat('0',64), $1::timestamptz, $1::timestamptz
  FROM (VALUES ('zz', 'attendance', 'send_message'), ('00', 'result', 'ocr_completed')) n(id,family,kind)`, now)

			dc := &failingPost{err: tc.first}
			e := newEngine(store, dc, nil, Options{
				Clock: func() time.Time { return now }, Roster: testRoster(),
				Logger: slog.New(slog.DiscardHandler), DiscordSendTimeout: time.Second, OutboxBackoffInitial: time.Second, OutboxBackoffMax: 5 * time.Second,
			})
			cycle := func() time.Time {
				t.Helper()
				next, _, err := e.runCycle(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return next
			}
			check := func(noticeID, status string, attempts int) {
				t.Helper()
				var got string
				var count int
				var terminal sql.NullTime
				if err := db.QueryRowContext(ctx, "SELECT status, attempt_count, terminal_at FROM public.discord_notifications WHERE id=$1", noticeID).Scan(&got, &count, &terminal); err != nil {
					t.Fatal(err)
				}
				if got != status || attempts != count || terminal.Valid != (status == "FAILED") || (terminal.Valid && !terminal.Time.Equal(now)) {
					t.Fatalf("%s: status %s attempts %d terminal %v", noticeID, got, count, terminal)
				}
			}
			cycle()
			expectedAttempts := 1
			if tc.maxAttempts == 2 {
				check(id, "PENDING", 1)
				next := cycle()
				check("zz", "PENDING", 0)
				if !next.After(now) || next.Sub(now) < tc.first.RetryAfter || len(dc.recorded()) != 1 {
					t.Fatalf("head not backed off: next %s, calls %+v", next, dc.recorded())
				}
				now = next
				cycle()
				expectedAttempts++
			}
			check(id, "FAILED", expectedAttempts)
			check("zz", "PENDING", 0)
			cycle()
			check("zz", "FAILED", 1)
			check("00", "PENDING", 0)
			wantSends := expectedAttempts
			if tc.payload != "" {
				wantSends = 0
			}
			if len(dc.recorded()) != wantSends {
				t.Fatalf("sent %d times, want %d", len(dc.recorded()), wantSends)
			}
		})
	}
}

func TestReminderExpiresBetweenPeekAndSend(t *testing.T) {
	t.Parallel()
	store, db := integrationStore(t)
	start := attendance.DateFromTime(testNow).AtTime(22, 0)
	p := attendance.NoticePayload{Kind: attendance.NoticeKindReminder, SessionID: testSessionID, StartAt: &start}
	for _, member := range testRoster().Members {
		p.Participants = append(p.Participants, attendance.NoticeParticipant{MemberID: member.UserID})
	}
	body, hash, err := p.MarshalPayload()
	if err != nil {
		t.Fatal(err)
	}
	// This reminder was backed off on a prior attempt.
	_, err = db.ExecContext(t.Context(), `
INSERT INTO public.discord_notifications (id, family, kind, dedupe_key, payload, payload_hash, attempt_count, next_attempt_at, created_at)
VALUES ('reminder', 'attendance', 'send_message', $1, $2::jsonb, $3, 1, $4::timestamptz, $4::timestamptz)`,
		p.SessionKey(), body, hash, start.Add(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	peek := true
	dc := &fakeDiscord{}
	e := newEngine(store, dc, nil, Options{
		Clock: func() time.Time {
			if peek {
				peek = false
				return start.Add(-time.Microsecond)
			}
			return start
		},
		Roster: testRoster(), Logger: slog.New(slog.DiscardHandler), DiscordSendTimeout: time.Second,
	})
	if _, _, err := e.runCycle(t.Context()); err != nil {
		t.Fatal(err)
	}
	var reason string
	var terminal time.Time
	var attempts int
	err = db.QueryRowContext(t.Context(), "SELECT cancel_reason, terminal_at, attempt_count FROM public.discord_notifications WHERE id='reminder' AND status='CANCELLED'").Scan(&reason, &terminal, &attempts)
	if err != nil || reason != "reminder_expired" || !terminal.Equal(start) || attempts != 1 || len(dc.recorded()) > 0 {
		t.Fatalf("expired reminder: %s at %s, %d attempts, calls %+v, %v", reason, terminal, attempts, dc.recorded(), err)
	}
	if next, _, err := e.runCycle(t.Context()); err != nil || !next.After(start) {
		t.Fatalf("scheduler after expiry: %v, %v", next, err)
	}
}
