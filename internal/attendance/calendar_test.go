package attendance_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"momo-summit/internal/attendance"
)

func TestJSTCalendarRoundTrips(t *testing.T) {
	t.Parallel()

	// ISO week 1 is the week containing January 4. Walk its seven days
	// at a time, independently of WeekKeyFromTime's ISOWeek calculation.
	jst := time.FixedZone("test UTC+9", 9*60*60)
	firstMonday := func(year int) time.Time {
		day := time.Date(year, time.January, 4, 0, 0, 0, 0, jst)
		for day.Weekday() != time.Monday {
			day = day.AddDate(0, 0, -1)
		}
		return day
	}
	for year := 2019; year <= 2030; year++ {
		end := firstMonday(year + 1)
		week := 1
		for monday := firstMonday(year); monday.Before(end); monday = monday.AddDate(0, 0, 7) {
			key := fmt.Sprintf("%04d-W%02d", year, week)
			parsedWeek, err := attendance.ParseWeekKey(key)
			if err != nil || parsedWeek.String() != key {
				t.Fatalf("ParseWeekKey(%q) = %q, %v", key, parsedWeek, err)
			}
			for i := range 7 {
				day := monday.AddDate(0, 0, i)
				iso := day.Format(time.DateOnly)
				date, err := attendance.ParseDate(iso)
				if err != nil || date.String() != iso || !date.AtTime(0, 0).Equal(day) || date.Weekday() != day.Weekday() {
					t.Fatalf("ParseDate(%q) = %q (weekday=%s), %v; want midnight %s", iso, date, date.Weekday(), err, day)
				}
				// Verify both the start (15:00 UTC prev day) and end (14:59:59.999999999 UTC same day) of the JST day.
				for _, instant := range [...]time.Time{day.UTC(), day.Add(24*time.Hour - time.Nanosecond).UTC()} {
					if got := attendance.DateFromTime(instant); got != date {
						t.Fatalf("DateFromTime(%s) = %s, want %s", instant, got, iso)
					}
					if got := attendance.WeekKeyFromTime(instant); got != parsedWeek {
						t.Fatalf("WeekKeyFromTime(%s) = %s, want %s", instant, got, key)
					}
				}
				if got, want := date.AddDays(1).String(), day.AddDate(0, 0, 1).Format(time.DateOnly); got != want {
					t.Fatalf("%s + 1 day = %s, want %s", date, got, want)
				}
				if got, want := date.AddDays(-1).String(), day.AddDate(0, 0, -1).Format(time.DateOnly); got != want {
					t.Fatalf("%s - 1 day = %s, want %s", date, got, want)
				}
				isFriday := day.Weekday() == time.Friday
				for _, probe := range [...]struct {
					at   time.Time
					want bool
				}{
					{day.Add(8*time.Hour - time.Nanosecond), false},
					{day.Add(8 * time.Hour), isFriday},
					{day.Add(21*time.Hour + 30*time.Minute - time.Nanosecond), isFriday},
					{day.Add(21*time.Hour + 30*time.Minute), false},
				} {
					if got := attendance.InWeeklyAskWindow(probe.at.UTC()); got != probe.want {
						t.Fatalf("InWeeklyAskWindow(%s) = %t, want %t", probe.at, got, probe.want)
					}
				}
			}
			week++
		}
		invalid := fmt.Sprintf("%04d-W%02d", year, week)
		if _, err := attendance.ParseWeekKey(invalid); err == nil {
			t.Fatalf("accepted %s after the last week of ISO year %d", invalid, year)
		}
	}
}

func TestNextFridayAskAcrossWeeks(t *testing.T) {
	t.Parallel()

	// Thursday 23:00 UTC is Friday 08:00 JST. Throughout the half-open
	// interval [previous, next), the next weekly ask must be exactly next.
	const interval = 7 * 24 * time.Hour
	start := time.Date(2019, time.December, 26, 23, 0, 0, 0, time.UTC)
	for previous := start; previous.Year() <= 2030; previous = previous.Add(interval) {
		next := previous.Add(interval)
		for day := range 7 {
			from := previous.Add(time.Duration(day) * 24 * time.Hour)
			for _, now := range []time.Time{from, from.Add(24*time.Hour - time.Nanosecond)} {
				if got := attendance.NextFridayAsk(now); !got.Equal(next) || got.Location() != attendance.JST {
					t.Fatalf("NextFridayAsk(%s) = %s, want %s in JST", now, got, next)
				}
			}
		}
	}
}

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
