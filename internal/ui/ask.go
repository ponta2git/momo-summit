package ui

import (
	"strings"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

// askChoices are the five answer buttons in display order.
var askChoices = []attendance.Choice{
	attendance.ChoiceT2200,
	attendance.ChoiceT2230,
	attendance.ChoiceT2300,
	attendance.ChoiceT2330,
	attendance.ChoiceAbsent,
}

// RenderAskMessage builds the public attendance message purely from the
// persisted session, its responses, and the roster: a mention of all four
// members, every member's answer, one row of five buttons that are disabled
// once the session leaves ASKING, and a footer with the tentative start time
// or the final outcome.
func RenderAskMessage(view attendance.SessionView, roster attendance.Roster) discord.Message {
	s := view.Session
	mentions := make([]string, 0, len(roster.Members))
	for _, m := range roster.Members {
		mentions = append(mentions, "<@"+string(m.UserID)+">")
	}

	lines := []string{
		strings.Join(mentions, " "),
		"🎲 桃鉄1年勝負、出欠確認です",
		"",
		"開催候補日: " + formatDate(s.CandidateDate) + " " + string(attendance.Slot2200) + " 以降",
		"回答締切:   " + formatClock(s.DeadlineAt),
		"ボタン:     参加できる一番早い時間を選んでください",
		"補足:       " + string(attendance.Slot2300) + " を選ぶと " + string(attendance.Slot2300) + "/" + string(attendance.Slot2330) + " に参加できるものとして集計します",
		"予定が合わない場合は「" + absentLabel + "」を選んでください（今回はお流れになります）",
		"",
		"回答状況",
	}
	lines = appendAnswerLines(lines, roster, view.Responses)
	if footer := askFooter(view, roster); footer != "" {
		lines = append(lines, "", footer)
	}

	disabled := s.Status != attendance.StatusAsking
	buttons := make([]discord.Button, 0, len(askChoices))
	for _, c := range askChoices {
		style := discord.ButtonStyleSecondary
		if c == attendance.ChoiceAbsent {
			style = discord.ButtonStyleDanger
		}
		buttons = append(buttons, discord.Button{
			CustomID: FormatAskCustomID(s.LegacyID, c),
			Label:    choiceLabel(c),
			Style:    style,
			Disabled: disabled,
		})
	}

	return discord.Message{
		Content:  strings.Join(lines, "\n"),
		Mentions: discord.MentionUsers(roster.UserIDs()...),
		Buttons:  buttons,
	}
}

// askFooter returns the tentative start while answers are open, the final
// outcome once the session has ended, or "" when there is nothing to add.
func askFooter(view attendance.SessionView, roster attendance.Roster) string {
	s := view.Session
	switch s.Status {
	case attendance.StatusAsking:
		if slot, ok := attendance.StartSlot(roster, view.Responses); ok {
			return "いまの見込み: " + string(slot) + " 開始（" + formatClock(s.DeadlineAt) + " に確定）"
		}
		return ""
	case attendance.StatusDecided:
		return decidedFooter(s)
	case attendance.StatusCompleted:
		switch s.CancelReason {
		case attendance.CancelReasonNone:
			return decidedFooter(s)
		case attendance.CancelReasonManualCancelled:
			return footerCancelled
		case attendance.CancelReasonAbsent, attendance.CancelReasonDeadlineUnanswered, attendance.CancelReasonSaturdayCancelled:
			return footerClosed
		default:
			return footerClosed
		}
	case attendance.StatusPostponed:
		return footerPostponed
	case attendance.StatusSkipped:
		return footerClosed
	default:
		return footerClosed
	}
}

const (
	footerClosed    = "🛑 今回はお流れです。回答は締め切りました"
	footerPostponed = "🛑 今回はお流れです。土曜回の出欠確認を送ります"
	footerCancelled = "🛑 この募集はキャンセルされました"
)

func decidedFooter(s attendance.Session) string {
	if s.DecidedStartAt == nil {
		return footerClosed
	}
	return "✅ みんなの回答がそろいました。" + formatClock(*s.DecidedStartAt) + " 開始で確定です"
}

// RenderInitialAsk reconstructs a newly created session from its outbox
// payload and persisted candidate date. No answers can exist until delivery binds the public message ID.
func RenderInitialAsk(p attendance.NoticePayload, candidateDate string, roster attendance.Roster) (discord.Message, bool) {
	date, err := attendance.ParseDate(candidateDate)
	if err != nil || !isCanonicalUUID(string(p.SessionID)) || p.Kind != attendance.NoticeKindAsk {
		return discord.Message{}, false
	}
	view := attendance.SessionView{Session: attendance.Session{
		LegacyID: string(p.SessionID), CandidateDate: date,
		DeadlineAt: attendance.DeadlineOf(date), Status: attendance.StatusAsking,
	}}
	return RenderAskMessage(view, roster), true
}
