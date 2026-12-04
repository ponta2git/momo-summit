package ui_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

const (
	testSessionID = "11111111-2222-4333-8444-555555555555"
	weekNonce     = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
)

// testRoster returns four fictional members in roster order.
func testRoster() attendance.Roster {
	return attendance.Roster{Members: []attendance.Member{
		{UserID: "323456789012345678", DisplayName: "メンバーA", Index: 0},
		{UserID: "423456789012345678", DisplayName: "メンバーB", Index: 1},
		{UserID: "523456789012345678", DisplayName: "メンバーC", Index: 2},
		{UserID: "623456789012345678", DisplayName: "メンバーD", Index: 3},
	}}
}

func jst2026(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, attendance.JST)
}

// mustDate parses a YYYY-MM-DD literal that the test knows to be valid.
func mustDate(tb testing.TB, s string) attendance.Date {
	tb.Helper()
	d, err := attendance.ParseDate(s)
	if err != nil {
		tb.Fatalf("ParseDate(%q): %v", s, err)
	}
	return d
}

// mustWeekKey parses a YYYY-Www literal that the test knows to be valid.
func mustWeekKey(tb testing.TB, s string) attendance.WeekKey {
	tb.Helper()
	w, err := attendance.ParseWeekKey(s)
	if err != nil {
		tb.Fatalf("ParseWeekKey(%q): %v", s, err)
	}
	return w
}

func askingSession(t *testing.T, date string) attendance.Session {
	t.Helper()
	d := mustDate(t, date)
	return attendance.Session{
		ID:            testSessionID,
		LegacyID:      testSessionID,
		CandidateDate: d,
		Source:        attendance.SourceManual,
		Status:        attendance.StatusAsking,
		DeadlineAt:    attendance.DeadlineOf(d),
	}
}

func answers(roster attendance.Roster, choices ...attendance.Choice) []attendance.Response {
	out := make([]attendance.Response, 0, len(choices))
	for i, c := range choices {
		if c != "" {
			out = append(out, attendance.Response{MemberID: roster.Members[i].UserID, Choice: c})
		}
	}
	return out
}

// assertMessage fails unless got is exactly want: text, mentions, buttons
// and nonce.
func assertMessage(t *testing.T, got, want discord.Message) {
	t.Helper()
	if got.Content != want.Content {
		t.Errorf("content =\n%s\nwant\n%s", got.Content, want.Content)
	}
	if !reflect.DeepEqual(got.Mentions, want.Mentions) {
		t.Errorf("mentions = %+v, want %+v", got.Mentions, want.Mentions)
	}
	if !slices.Equal(got.Buttons, want.Buttons) {
		t.Errorf("buttons = %+v, want %+v", got.Buttons, want.Buttons)
	}
	if got.Nonce != want.Nonce {
		t.Errorf("nonce = %q, want %q", got.Nonce, want.Nonce)
	}
}
