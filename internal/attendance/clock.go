package attendance

import (
	"errors"
	"fmt"
	"strconv"
	"time"
)

// JST is the fixed Asia/Tokyo timezone (UTC+9, DST not applicable per contract).
var JST = time.FixedZone("Asia/Tokyo", 9*60*60)

// Snapshot returns t as the single JST instant one operation decides with.
// It is truncated to the microsecond precision of PostgreSQL timestamptz, so
// a value written and read back compares equal to the one used in decisions.
func Snapshot(t time.Time) time.Time {
	return t.In(JST).Truncate(time.Microsecond)
}

// Date is a validated JST calendar date formatted as YYYY-MM-DD.
// Passing it as text ($n::date) keeps SQL independent of DB session TimeZone.
type Date struct {
	iso string
}

// ParseDate parses a strict YYYY-MM-DD calendar date in JST and rejects
// non-existent calendar dates such as 2026-02-30.
func ParseDate(s string) (Date, error) {
	if len(s) != len(time.DateOnly) {
		return Date{}, errors.New("invalid date format")
	}
	parsed, err := time.ParseInLocation(time.DateOnly, s, JST)
	if err != nil {
		return Date{}, errors.New("invalid calendar date")
	}
	if parsed.Format(time.DateOnly) != s {
		return Date{}, errors.New("non-canonical calendar date")
	}
	return Date{iso: s}, nil
}

// DateFromTime converts an instant to its JST calendar date.
func DateFromTime(t time.Time) Date {
	return Date{iso: t.In(JST).Format(time.DateOnly)}
}

// String returns the YYYY-MM-DD representation.
func (d Date) String() string {
	return d.iso
}

// IsZero reports whether d is unset.
func (d Date) IsZero() bool {
	return d.iso == ""
}

// AtTime returns a JST instant on d at the given hour and minute.
func (d Date) AtTime(hour, minute int) time.Time {
	base, _ := time.ParseInLocation(time.DateOnly, d.iso, JST)
	return time.Date(base.Year(), base.Month(), base.Day(), hour, minute, 0, 0, JST)
}

// AddDays returns the calendar date offset by days in JST.
func (d Date) AddDays(days int) Date {
	return DateFromTime(d.AtTime(0, 0).AddDate(0, 0, days))
}

// Weekday returns the JST weekday of d.
func (d Date) Weekday() time.Weekday {
	return d.AtTime(0, 0).Weekday()
}

// WeekKey is an ISO week key formatted as YYYY-Www using ISO week-year and week.
type WeekKey struct {
	key string
}

// WeekKeyFromTime computes the JST ISO week key for instant t.
func WeekKeyFromTime(t time.Time) WeekKey {
	year, week := t.In(JST).ISOWeek()
	return WeekKey{key: fmt.Sprintf("%04d-W%02d", year, week)}
}

// ParseWeekKey parses and validates an ISO week key formatted as YYYY-Www
// using unsigned ASCII digits and verifying the week exists in that ISO year.
func ParseWeekKey(s string) (WeekKey, error) {
	if len(s) != 8 || s[4] != '-' || s[5] != 'W' || !isASCIIDigits(s[0:4]) || !isASCIIDigits(s[6:8]) {
		return WeekKey{}, errors.New("invalid week key format")
	}
	year, err := strconv.Atoi(s[0:4])
	if err != nil || year < 1970 || year > 9999 {
		return WeekKey{}, errors.New("invalid week key year")
	}
	week, err := strconv.Atoi(s[6:8])
	if err != nil || week < 1 || week > 53 {
		return WeekKey{}, errors.New("invalid week key number")
	}
	// Verify week 53 actually exists in that ISO year (Dec 28 is always in the last ISO week).
	_, lastWeek := time.Date(year, time.December, 28, 0, 0, 0, 0, JST).ISOWeek()
	if week > lastWeek {
		return WeekKey{}, errors.New("week number does not exist in iso year")
	}
	return WeekKey{key: s}, nil
}

func isASCIIDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// String returns the YYYY-Www string.
func (w WeekKey) String() string {
	return w.key
}

// IsZero reports whether w is unset.
func (w WeekKey) IsZero() bool {
	return w.key == ""
}

// DeadlineOf returns the attendance deadline (21:30 JST) for candidateDate.
func DeadlineOf(candidateDate Date) time.Time {
	return candidateDate.AtTime(DeadlineHour, DeadlineMinute)
}

// StartTimeOf returns the JST start instant for candidateDate and startSlot.
func StartTimeOf(candidateDate Date, slot Slot) time.Time {
	hour, minute := slot.Clock()
	return candidateDate.AtTime(hour, minute)
}

// ReminderOf returns the 15-minute-prior reminder instant in JST.
func ReminderOf(candidateDate Date, slot Slot) time.Time {
	return StartTimeOf(candidateDate, slot).Add(-ReminderLead)
}

// InWeeklyAskWindow reports whether Friday's recruitment can still be opened.
func InWeeklyAskWindow(now time.Time) bool {
	local := now.In(JST)
	if local.Weekday() != time.Friday {
		return false
	}
	mins := local.Hour()*60 + local.Minute()
	return mins >= AskHour*60 && mins < DeadlineHour*60+DeadlineMinute
}

// NextFridayAsk returns the next Friday 08:00 JST strictly after now.
func NextFridayAsk(now time.Time) time.Time {
	local := now.In(JST)
	daysUntilFriday := (int(time.Friday) - int(local.Weekday()) + 7) % 7
	candidate := time.Date(local.Year(), local.Month(), local.Day()+daysUntilFriday, AskHour, 0, 0, 0, JST)
	if !candidate.After(local) {
		candidate = candidate.AddDate(0, 0, 7)
	}
	return candidate
}
