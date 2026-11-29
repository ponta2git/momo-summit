package ui

import (
	"fmt"
	"time"

	"momo-summit/internal/attendance"
)

var weekdayNames = [...]string{"日", "月", "火", "水", "木", "金", "土"}

// formatDate renders a candidate date as 2026-04-24(金).
func formatDate(d attendance.Date) string {
	return d.String() + "(" + weekdayNames[d.Weekday()] + ")"
}

// formatClock renders the JST time of day of t as 21:30.
func formatClock(t time.Time) string {
	return t.In(attendance.JST).Format("15:04")
}

// formatDateTime renders t as 2026-04-24(金) 10:15 JST.
func formatDateTime(t time.Time) string {
	return formatDate(attendance.DateFromTime(t)) + " " + formatClock(t) + " JST"
}

// deadlineClock is the fixed answer deadline, 21:30.
func deadlineClock() string {
	return fmt.Sprintf("%02d:%02d", attendance.DeadlineHour, attendance.DeadlineMinute)
}

// choiceLabel is the button label of a choice; ok is false for values that
// are not one of the five buttons.
func choiceLabel(c attendance.Choice) (string, bool) {
	if slot, ok := c.Slot(); ok {
		return string(slot), true
	}
	if c == attendance.ChoiceAbsent {
		return absentLabel, true
	}
	return "", false
}

const (
	absentLabel     = "今回は欠席"
	unansweredLabel = "未回答"
)

// answerLines lists every roster member's latest answer in roster order.
func answerLines(roster attendance.Roster, responses []attendance.Response) []string {
	choices := make(map[attendance.MemberID]attendance.Choice, len(responses))
	for _, r := range responses {
		choices[r.MemberID] = r.Choice
	}
	lines := make([]string, 0, len(roster.Members))
	for _, m := range roster.Members {
		label, ok := choiceLabel(choices[m.UserID])
		if !ok {
			label = unansweredLabel
		}
		lines = append(lines, "- "+m.DisplayName+" : "+label)
	}
	return lines
}
