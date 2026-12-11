package ui

import (
	"strings"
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

const (
	absentLabel     = "今回は欠席"
	unansweredLabel = "未回答"
)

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

// appendAnswerLines lists every roster member's latest answer in roster order.
func appendAnswerLines(lines []string, roster attendance.Roster, responses []attendance.Response) []string {
	for _, m := range roster.Members {
		lines = append(lines, "- "+m.DisplayName+" : "+choiceLabel(attendance.MemberChoice(responses, m.UserID)))
	}
	return lines
}

// mention renders a Discord user mention. Whether it pings is decided
// separately by the message's allowed mentions.
func mention(userID string) string {
	return "<@" + userID + ">"
}

// mentionLine renders mentions of userIDs separated by spaces.
func mentionLine(userIDs []string) string {
	mentions := make([]string, len(userIDs))
	for i, id := range userIDs {
		mentions[i] = mention(id)
	}
	return strings.Join(mentions, " ")
}
