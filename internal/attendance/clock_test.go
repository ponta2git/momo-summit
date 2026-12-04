package attendance_test

import (
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func TestParseDate(t *testing.T) {
	t.Parallel()

	d, err := attendance.ParseDate("2026-04-24")
	if err != nil {
		t.Fatalf("ParseDate valid failed: %v", err)
	}
	if d.String() != "2026-04-24" {
		t.Fatalf("Date.String() = %q, want 2026-04-24", d.String())
	}
	if d.Weekday() != time.Friday {
		t.Fatalf("Weekday() = %v, want Friday", d.Weekday())
	}
	if got := d.AddDays(1).String(); got != "2026-04-25" {
		t.Fatalf("AddDays(1) = %q, want 2026-04-25", got)
	}

	for _, bad := range []string{"", "2026-2-4", "2026-02-30", "2100-02-29", "2026-13-01", "not-a-date"} {
		if _, err := attendance.ParseDate(bad); err == nil {
			t.Errorf("ParseDate(%q) expected error, got nil", bad)
		}
	}
}

func TestWeekKeyISOYearBoundaries(t *testing.T) {
	t.Parallel()

	cases := []struct {
		date string
		want string
	}{
		{"2025-12-29", "2026-W01"},
		{"2026-01-01", "2026-W01"},
		{"2026-12-31", "2026-W53"},
		{"2027-01-01", "2026-W53"},
		{"2026-04-24", "2026-W17"},
	}

	for _, tc := range cases {
		d, err := attendance.ParseDate(tc.date)
		if err != nil {
			t.Fatalf("ParseDate(%q): %v", tc.date, err)
		}
		got := attendance.WeekKeyFromTime(d.AtTime(8, 0)).String()
		if got != tc.want {
			t.Errorf("WeekKeyFromTime(%s) = %q, want %q", tc.date, got, tc.want)
		}
		if _, err := attendance.ParseWeekKey(tc.want); err != nil {
			t.Errorf("ParseWeekKey(%q) unexpected error: %v", tc.want, err)
		}
	}

	for _, bad := range []string{"2025-W53", "2026-W+1", "+026-W01", "2026-W00", "2026-W54"} {
		if _, err := attendance.ParseWeekKey(bad); err == nil {
			t.Errorf("ParseWeekKey(%q) expected error, got nil", bad)
		}
	}
}

func TestDeadlineReminderAndNextFridayAsk(t *testing.T) {
	t.Parallel()

	fri, err := attendance.ParseDate("2026-04-24")
	if err != nil {
		t.Fatal(err)
	}

	deadline := attendance.DeadlineOf(fri)
	wantDeadline := time.Date(2026, time.April, 24, 21, 30, 0, 0, attendance.JST)
	if !deadline.Equal(wantDeadline) {
		t.Fatalf("DeadlineOf = %v, want %v", deadline, wantDeadline)
	}

	reminder := attendance.ReminderOf(fri, attendance.Slot2300)
	wantReminder := time.Date(2026, time.April, 24, 22, 45, 0, 0, attendance.JST)
	if !reminder.Equal(wantReminder) {
		t.Fatalf("ReminderOf = %v, want %v", reminder, wantReminder)
	}

	// Exactly Friday 08:00 must return next week's Friday 08:00.
	atFri8 := time.Date(2026, time.April, 24, 8, 0, 0, 0, attendance.JST)
	next := attendance.NextFridayAsk(atFri8)
	wantNext := time.Date(2026, time.May, 1, 8, 0, 0, 0, attendance.JST)
	if !next.Equal(wantNext) {
		t.Fatalf("NextFridayAsk(Fri 08:00) = %v, want %v", next, wantNext)
	}

	// Just before Friday 08:00 returns same day 08:00.
	beforeFri8 := time.Date(2026, time.April, 24, 7, 59, 59, 0, attendance.JST)
	if got := attendance.NextFridayAsk(beforeFri8); !got.Equal(atFri8) {
		t.Fatalf("NextFridayAsk(Fri 07:59:59) = %v, want %v", got, atFri8)
	}

	windowCases := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"Thursday night", time.Date(2026, time.April, 23, 23, 59, 59, 0, attendance.JST), false},
		{"Friday just before open", atFri8.Add(-time.Nanosecond), false},
		{"Friday at open", atFri8, true},
		{"Friday midday", time.Date(2026, time.April, 24, 12, 0, 0, 0, attendance.JST), true},
		{"Friday just before deadline", deadline.Add(-time.Nanosecond), true},
		{"Friday at deadline", deadline, false},
		{"Saturday morning", time.Date(2026, time.April, 25, 8, 0, 0, 0, attendance.JST), false},
	}
	for _, tc := range windowCases {
		if got := attendance.InWeeklyAskWindow(tc.at.UTC()); got != tc.want {
			t.Errorf("InWeeklyAskWindow(%s = %v) = %t, want %t", tc.name, tc.at, got, tc.want)
		}
	}
}

func TestNoticePayloadAndNonce(t *testing.T) {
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
	if got, want := p.DedupeKey(), "00000000-0000-4000-8000-000000000002:ask"; got != want {
		t.Fatalf("migrated DedupeKey = %q, want %q", got, want)
	}
	p.LegacyID = ""
	if got, want := p.DedupeKey(), "00000000-0000-4000-8000-000000000001:ask"; got != want {
		t.Fatalf("canonical DedupeKey = %q, want %q", got, want)
	}
	weekly := attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W48"}
	if got, want := weekly.DedupeKey(), "2026-W48:weekly_ask_disabled"; got != want {
		t.Fatalf("weekly DedupeKey = %q, want %q", got, want)
	}

	nonce := attendance.DiscordNonce("att_0001777000000000000_000_deadbeef")
	if len(nonce) != 25 {
		t.Fatalf("DiscordNonce length = %d, want 25", len(nonce))
	}

	kinds := attendance.SessionNoticeKinds()
	if len(kinds) != 6 {
		t.Fatalf("SessionNoticeKinds count = %d, want 6", len(kinds))
	}
	for _, k := range kinds {
		switch k {
		case attendance.NoticeKindAsk,
			attendance.NoticeKindDecided,
			attendance.NoticeKindReminder,
			attendance.NoticeKindCancelled,
			attendance.NoticeKindPostponed,
			attendance.NoticeKindManualCancelled:
		case attendance.NoticeKindWeeklyAskDisabled:
			t.Errorf("weekly_ask_disabled must not be in SessionNoticeKinds")
		}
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
