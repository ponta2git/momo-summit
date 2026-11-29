package ui

import (
	"strings"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

// RenderStatus builds the read-only /status reply shown only to the caller:
// the JST time of now, this week's Friday auto-ask state, and the active
// session with every member's answer.
func RenderStatus(now time.Time, snap attendance.StatusSnapshot, roster attendance.Roster) discord.Message {
	lines := []string{
		"📋 出欠確認の状態",
		"現在時刻: " + formatDateTime(now),
		"今週（" + snap.Week.String() + "）の金曜自動募集: " + weeklyAskLabel(snap.WeeklySchedule, roster),
	}
	if active := snap.ActiveSession; active == nil {
		lines = append(lines, "進行中の募集: なし")
	} else {
		s := active.Session
		lines = append(lines,
			"進行中の募集: "+formatDate(s.CandidateDate)+" "+sourceLabel(s.Source)+"・"+activeStateLabel(s),
			"回答状況",
		)
		lines = append(lines, answerLines(roster, active.Responses)...)
	}
	return discord.Message{
		Content:   strings.Join(lines, "\n"),
		Mentions:  discord.MentionNone(),
		Ephemeral: true,
	}
}

func weeklyAskLabel(ws *attendance.WeeklySchedule, roster attendance.Roster) string {
	switch {
	case ws == nil:
		return "未作成"
	case ws.AutoSessionID != "":
		return "作成済み"
	case ws.DisabledAt != nil:
		// Stops migrated from the old bot may not record who stopped them.
		for _, m := range roster.Members {
			if ws.DisabledBy != "" && m.UserID == ws.DisabledBy {
				return "停止済み（実行: " + m.DisplayName + "）"
			}
		}
		return "停止済み（実行者不明）"
	default:
		return "未作成"
	}
}

func sourceLabel(src attendance.Source) string {
	switch src {
	case attendance.SourceManual:
		return "手動募集"
	case attendance.SourceWeeklyAuto:
		return "金曜自動募集"
	case attendance.SourcePostponed:
		return "土曜回（順延）"
	case attendance.SourceLegacy:
		return "旧データ"
	default:
		return "旧データ"
	}
}

func activeStateLabel(s attendance.Session) string {
	if s.Status != attendance.StatusDecided {
		return "回答受付中（締切 " + formatClock(s.DeadlineAt) + "）"
	}
	label := "開催確定"
	if s.DecidedStartAt != nil {
		label += " " + formatClock(*s.DecidedStartAt) + " 開始"
	}
	if s.ReminderAt != nil {
		label += "（リマインド " + formatClock(*s.ReminderAt) + "）"
	}
	return label
}
