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
	if p.Kind != attendance.NoticeKindWeeklyAskDisabled && !hasCanonicalSessionIDs(p) {
		return discord.Message{}, false
	}
	switch p.Kind {
	case attendance.NoticeKindAsk:
		return renderInitialAsk(p, roster)
	case attendance.NoticeKindDecided, attendance.NoticeKindReminder:
		return renderEventNotice(p, roster)
	case attendance.NoticeKindCancelled, attendance.NoticeKindPostponed:
		return renderCancelledNotice(p, roster)
	case attendance.NoticeKindManualCancelled:
		return renderManualCancelled(p, roster)
	case attendance.NoticeKindWeeklyAskDisabled:
		return renderWeeklyStop(p, roster)
	default:
		return discord.Message{}, false
	}
}

// hasCanonicalSessionIDs reports whether a session notice addresses its
// session by canonical UUIDs, as every custom_id built from it must.
func hasCanonicalSessionIDs(p attendance.NoticePayload) bool {
	return isCanonicalUUID(string(p.SessionID)) && (p.LegacyID == "" || isCanonicalUUID(p.LegacyID))
}

func renderManualCancelled(p attendance.NoticePayload, roster attendance.Roster) (discord.Message, bool) {
	date, err := attendance.ParseDate(p.CandidateDate)
	if err != nil || !isCanonicalSnowflake(string(p.ActorUserID)) {
		return discord.Message{}, false
	}
	name, _ := displayName(roster, p.ActorUserID)
	return rosterNotice("🛑 "+formatDate(date)+" の募集をキャンセルしました（実行: "+name+"）", roster), true
}

func renderWeeklyStop(p attendance.NoticePayload, roster attendance.Roster) (discord.Message, bool) {
	week, err := attendance.ParseWeekKey(p.WeekKey)
	if err != nil || !isCanonicalSnowflake(string(p.ActorUserID)) || p.SessionID != "" || p.LegacyID != "" {
		return discord.Message{}, false
	}
	mentions := discord.MentionNone()
	if _, ok := roster.Member(p.ActorUserID); ok {
		mentions = discord.MentionUsers(string(p.ActorUserID))
	}
	return discord.Message{
		Content:  "🛑 " + week.String() + " の金曜自動募集はお休みです。手動募集は利用できます。（実行: " + mention(string(p.ActorUserID)) + "）",
		Mentions: mentions,
	}, true
}

func renderCancelledNotice(p attendance.NoticePayload, roster attendance.Roster) (discord.Message, bool) {
	var content string
	switch p.CancelReason {
	case attendance.CancelReasonDeadlineUnanswered:
		content = "🛑 21:30 までに4人分の回答がそろわなかったため、今回はお流れです。"
	case attendance.CancelReasonSaturdayCancelled:
		content = "🛑 土曜回も予定がそろわなかったため、この回はお流れです。"
	case attendance.CancelReasonAbsent:
		content = "🛑 今回は予定がそろわなかったため、お流れです。"
	case attendance.CancelReasonNone, attendance.CancelReasonManualCancelled:
		return discord.Message{}, false
	default:
		return discord.Message{}, false
	}
	if p.Kind == attendance.NoticeKindPostponed {
		if p.CancelReason == attendance.CancelReasonSaturdayCancelled {
			return discord.Message{}, false
		}
		return discord.Message{Content: content}, true
	}
	return rosterNotice(content, roster), true
}

func rosterNotice(content string, roster attendance.Roster) discord.Message {
	ids := roster.UserIDs()
	return discord.Message{Content: mentionLine(ids) + "\n" + content, Mentions: discord.MentionUsers(ids...)}
}

func renderEventNotice(p attendance.NoticePayload, roster attendance.Roster) (discord.Message, bool) {
	if p.StartAt == nil || p.StartAt.IsZero() || len(p.Participants) != attendance.FixedMemberCount {
		return discord.Message{}, false
	}
	ids := make([]string, 0, len(p.Participants))
	var allowed, answers []string
	for _, participant := range p.Participants {
		id := string(participant.MemberID)
		if !isCanonicalSnowflake(id) || slices.Contains(ids, id) {
			return discord.Message{}, false
		}
		ids = append(ids, id)
		name, inRoster := displayName(roster, participant.MemberID)
		if inRoster {
			allowed = append(allowed, id)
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
	mentions := discord.MentionNone()
	if len(allowed) > 0 {
		mentions = discord.MentionUsers(allowed...)
	}
	return discord.Message{Content: mentionLine(ids) + "\n" + content, Mentions: mentions}, true
}

func isCanonicalSnowflake(s string) bool {
	n, err := strconv.ParseUint(s, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == s
}

// displayName returns a roster member's configured name. A member who has
// left the roster is shown as a mention instead; inRoster reports which.
func displayName(roster attendance.Roster, id attendance.MemberID) (name string, inRoster bool) {
	if m, ok := roster.Member(id); ok {
		return m.DisplayName, true
	}
	return mention(string(id)), false
}
