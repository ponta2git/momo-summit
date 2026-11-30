package ui

import (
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

// choiceLabel returns the display label of a choice, or unansweredLabel for an
// unset or unrecognized choice.
func choiceLabel(c attendance.Choice) string {
	if slot, ok := c.Slot(); ok {
		return string(slot)
	}
	if c == attendance.ChoiceAbsent {
		return absentLabel
	}
	return unansweredLabel
}

const (
	absentLabel     = "今回は欠席"
	unansweredLabel = "未回答"
)

// appendAnswerLines lists every roster member's latest answer in roster order.
func appendAnswerLines(lines []string, roster attendance.Roster, responses []attendance.Response) []string {
	for _, m := range roster.Members {
		lines = append(lines, "- "+m.DisplayName+" : "+choiceLabel(attendance.MemberChoice(responses, m.UserID)))
	}
	return lines
}

func findMember(roster attendance.Roster, id attendance.MemberID) (attendance.Member, bool) {
	if id == "" {
		return attendance.Member{}, false
	}
	for _, m := range roster.Members {
		if m.UserID == id {
			return m, true
		}
	}
	return attendance.Member{}, false
}
