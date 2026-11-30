package ui

import (
	"slices"
	"strconv"
	"strings"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

// RenderNotice rebuilds a public post from immutable outbox inputs. The
// allowlist is restricted to members still in the configured roster.
func RenderNotice(p attendance.NoticePayload, roster attendance.Roster) (discord.Message, bool) {
	if !isCanonicalUUID(string(p.SessionID)) {
		return discord.Message{}, false
	}
	switch p.Kind {
	case attendance.NoticeKindAsk:
		return RenderInitialAsk(p, roster)
	case attendance.NoticeKindDecided, attendance.NoticeKindReminder:
		return renderEventNotice(p, roster)
	case attendance.NoticeKindCancelled:
		var content string
		switch p.CancelReason {
		case attendance.CancelReasonDeadlineUnanswered:
			content = "🛑 21:30 までに4人分の回答がそろわなかったため、今回はお流れです。"
		case attendance.CancelReasonSaturdayCancelled:
			content = "🛑 土曜回も予定がそろわなかったため、この回はお流れです。"
		case attendance.CancelReasonNone, attendance.CancelReasonAbsent, attendance.CancelReasonManualCancelled:
		}
		if content == "" {
			return discord.Message{}, false
		}
		ids := roster.UserIDs()
		return discord.Message{Content: mentionLine(ids) + "\n" + content, Mentions: discord.MentionUsers(ids...)}, true
	case attendance.NoticeKindPostponed, attendance.NoticeKindManualCancelled, attendance.NoticeKindWeeklyAskDisabled:
	}
	return discord.Message{}, false
}

func renderEventNotice(p attendance.NoticePayload, roster attendance.Roster) (discord.Message, bool) {
	if p.StartAt == nil || p.StartAt.IsZero() || len(p.Participants) != attendance.FixedMemberCount {
		return discord.Message{}, false
	}
	ids := make([]string, 0, len(p.Participants))
	var allowed, answers []string
	for _, participant := range p.Participants {
		id := string(participant.MemberID)
		if n, err := strconv.ParseUint(id, 10, 64); err != nil || n == 0 || slices.Contains(ids, id) {
			return discord.Message{}, false
		}
		ids = append(ids, id)
		name := "<@" + id + ">"
		for _, member := range roster.Members {
			if participant.MemberID == member.UserID {
				name = member.DisplayName
				allowed = append(allowed, id)
				break
			}
		}
		if p.Kind == attendance.NoticeKindDecided {
			slot, ok := participant.Choice.Slot()
			if !ok {
				return discord.Message{}, false
			}
			answers = append(answers, "- "+name+" : "+string(slot))
		}
	}
	start := formatClock(*p.StartAt)
	content := "⏰ 15分後に開始です（" + start + " 開始）"
	if p.Kind == attendance.NoticeKindDecided {
		content = "🎉 桃鉄1年勝負、開催です！\n\n開始: " + start + "\n回答内訳:\n" + strings.Join(answers, "\n")
	}
	return discord.Message{Content: mentionLine(ids) + "\n" + content, Mentions: discord.MentionUsers(allowed...)}, true
}

func mentionLine(ids []string) string {
	mentions := make([]string, 0, len(ids))
	for _, id := range ids {
		mentions = append(mentions, "<@"+id+">")
	}
	return strings.Join(mentions, " ")
}
