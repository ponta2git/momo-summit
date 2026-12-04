package attendance_test

import (
	"testing"

	"momo-summit/internal/attendance"
)

// fourMembers returns a roster of four members with short fictional IDs.
func fourMembers() attendance.Roster {
	return attendance.Roster{Members: []attendance.Member{
		{UserID: "1", Index: 0},
		{UserID: "2", Index: 1},
		{UserID: "3", Index: 2},
		{UserID: "4", Index: 3},
	}}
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
