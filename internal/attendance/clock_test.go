package attendance_test

import (
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func TestParseDate(t *testing.T) {
	t.Parallel()

	d := mustDate(t, "2026-04-24")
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
		got := attendance.WeekKeyFromTime(mustDate(t, tc.date).AtTime(8, 0)).String()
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

func TestDeadlineAndEventTimes(t *testing.T) {
	t.Parallel()

	fri := mustDate(t, "2026-04-24")
	if got, want := attendance.DeadlineOf(fri), time.Date(2026, time.April, 24, 21, 30, 0, 0, attendance.JST); !got.Equal(want) {
		t.Errorf("DeadlineOf = %v, want %v", got, want)
	}
	start, reminder := attendance.EventTimes(fri, attendance.Slot2300)
	if want := time.Date(2026, time.April, 24, 23, 0, 0, 0, attendance.JST); !start.Equal(want) {
		t.Errorf("start = %v, want %v", start, want)
	}
	if want := time.Date(2026, time.April, 24, 22, 45, 0, 0, attendance.JST); !reminder.Equal(want) {
		t.Errorf("reminder = %v, want %v", reminder, want)
	}
}

func TestNextFridayAskAroundFridayOpen(t *testing.T) {
	t.Parallel()

	atFri8 := time.Date(2026, time.April, 24, 8, 0, 0, 0, attendance.JST)
	tests := []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{"just before opening returns the same day", atFri8.Add(-time.Second), atFri8},
		{"exactly at opening returns next week", atFri8, time.Date(2026, time.May, 1, 8, 0, 0, 0, attendance.JST)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := attendance.NextFridayAsk(tc.now); !got.Equal(tc.want) {
				t.Fatalf("NextFridayAsk(%v) = %v, want %v", tc.now, got, tc.want)
			}
		})
	}
}

func TestInWeeklyAskWindow(t *testing.T) {
	t.Parallel()

	atFri8 := time.Date(2026, time.April, 24, 8, 0, 0, 0, attendance.JST)
	deadline := time.Date(2026, time.April, 24, 21, 30, 0, 0, attendance.JST)
	tests := []struct {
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
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := attendance.InWeeklyAskWindow(tc.at.UTC()); got != tc.want {
				t.Fatalf("InWeeklyAskWindow(%v) = %t, want %t", tc.at, got, tc.want)
			}
		})
	}
}
