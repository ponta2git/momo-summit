package attendance_test

import (
	"slices"
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func TestNoticePayloadDedupeKey(t *testing.T) {
	t.Parallel()

	const (
		canonicalID = "00000000-0000-4000-8000-000000000001"
		migratedID  = "00000000-0000-4000-8000-000000000002"
	)
	tests := []struct {
		name    string
		payload attendance.NoticePayload
		want    string
	}{
		{
			name:    "canonical session",
			payload: attendance.NoticePayload{Kind: attendance.NoticeKindAsk, SessionID: canonicalID},
			want:    canonicalID + ":ask",
		},
		{
			name:    "migrated session is addressed by its legacy ID",
			payload: attendance.NoticePayload{Kind: attendance.NoticeKindAsk, SessionID: canonicalID, LegacyID: migratedID},
			want:    migratedID + ":ask",
		},
		{
			name:    "weekly stop is addressed by its week",
			payload: attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W48"},
			want:    "2026-W48:weekly_ask_disabled",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.payload.DedupeKey(); got != tc.want {
				t.Fatalf("DedupeKey() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMarshalPayload(t *testing.T) {
	t.Parallel()

	p := attendance.NoticePayload{
		Kind:      attendance.NoticeKindAsk,
		SessionID: "00000000-0000-4000-8000-000000000001",
		LegacyID:  "00000000-0000-4000-8000-000000000002",
	}
	raw, hash, err := p.MarshalPayload()
	if err != nil {
		t.Fatalf("MarshalPayload: %v", err)
	}
	if raw == "" || len(hash) != 64 {
		t.Fatalf("unexpected payload (%q) or hash len (%d)", raw, len(hash))
	}
}

func TestDiscordNonce(t *testing.T) {
	t.Parallel()

	if got := attendance.DiscordNonce("att_0001777000000000000_000_deadbeef"); len(got) != 25 {
		t.Fatalf("DiscordNonce length = %d, want 25", len(got))
	}
}

func TestSessionNoticeKinds(t *testing.T) {
	t.Parallel()

	kinds := attendance.SessionNoticeKinds()
	if len(kinds) != 6 {
		t.Fatalf("SessionNoticeKinds count = %d, want 6", len(kinds))
	}
	if slices.Contains(kinds, attendance.NoticeKindWeeklyAskDisabled) {
		t.Errorf("weekly_ask_disabled must not be in SessionNoticeKinds")
	}
}

func TestWorkScheduleNextWake(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.April, 23, 12, 0, 0, 0, attendance.JST) // Thursday
	friday := time.Date(2026, time.April, 24, 8, 0, 0, 0, attendance.JST)
	deadline := time.Date(2026, time.April, 23, 21, 30, 0, 0, attendance.JST)
	headAt := now.Add(5 * time.Minute).UTC()
	overdue := now.Add(-time.Minute).UTC()

	tests := []struct {
		name string
		work attendance.WorkSchedule
		want time.Time
	}{
		{name: "idle defaults to next Friday", work: attendance.WorkSchedule{}, want: friday},
		{name: "session deadline before Friday", work: attendance.WorkSchedule{SessionAt: deadline}, want: deadline},
		{name: "head retry before session deadline", work: attendance.WorkSchedule{SessionAt: deadline, Head: &attendance.OutboxItem{NextAttemptAt: headAt}}, want: headAt},
		{name: "overdue head is returned directly", work: attendance.WorkSchedule{SessionAt: deadline, Head: &attendance.OutboxItem{NextAttemptAt: overdue}}, want: overdue},
		{name: "Friday before later retry", work: attendance.WorkSchedule{Head: &attendance.OutboxItem{NextAttemptAt: friday.Add(time.Hour)}}, want: friday},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.work.NextWake(now)
			if !got.Equal(tc.want) || got.Location() != attendance.JST {
				t.Errorf("NextWake = %v, want %v in JST", got, tc.want)
			}
		})
	}
}

// TestNextWakeIsEarliestAvailableCandidate checks, over every pairing of
// session and retry instants around now and Friday, that NextWake is the
// earliest of the candidates that exist.
func TestNextWakeIsEarliestAvailableCandidate(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.December, 31, 22, 0, 0, 0, time.UTC)
	friday := now.Add(time.Hour) // January 1 at 08:00 JST.
	candidates := []time.Time{{}, now.Add(-time.Minute), now, now.Add(time.Minute), friday, friday.Add(time.Minute)}
	for _, session := range candidates {
		for _, retry := range candidates {
			work := attendance.WorkSchedule{SessionAt: session}
			available := []time.Time{friday}
			if !session.IsZero() {
				available = append(available, session)
			}
			if !retry.IsZero() {
				available = append(available, retry)
				work.Head = &attendance.OutboxItem{NextAttemptAt: retry}
			}
			want := slices.MinFunc(available, time.Time.Compare)
			if got := work.NextWake(now); !got.Equal(want) || got.Location() != attendance.JST {
				t.Fatalf("NextWake(session=%v, retry=%v) = %v, want %v in JST", session, retry, got, want)
			}
		}
	}
}
