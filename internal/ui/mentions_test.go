package ui_test

import (
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

// TestDisplayNamesCannotChangeMentionTargets proves a security invariant
// over seeded random rosters whose display names carry mention syntax. Every
// renderer pings only the users its contract allows and shows each name
// verbatim, so no display name can widen who is pinged.
func TestDisplayNamesCannotChangeMentionTargets(t *testing.T) {
	t.Parallel()
	const seed1, seed2 = 23, 71
	rng := rand.New(rand.NewPCG(seed1, seed2))
	for trial := range 256 {
		roster := randomRoster(rng, trial)
		actor := roster.Members[trial%len(roster.Members)]
		var names []string
		for _, m := range roster.Members {
			names = append(names, m.DisplayName)
		}
		for _, r := range renderEveryMessage(t, roster, actor) {
			if !reflect.DeepEqual(r.msg.Mentions, r.mentions) {
				t.Fatalf("%s seed=(%d,%d) trial=%d names=%q: mentions=%+v, want %+v", r.renderer, seed1, seed2, trial, names, r.msg.Mentions, r.mentions)
			}
			if r.answerSuffix != "" {
				for _, name := range names {
					if !strings.Contains(r.msg.Content, "- "+name+r.answerSuffix) {
						t.Fatalf("%s seed=(%d,%d) trial=%d: missing answer line for %q", r.renderer, seed1, seed2, trial, name)
					}
				}
			}
			if !strings.Contains(r.msg.Content, r.contains) {
				t.Fatalf("%s seed=(%d,%d) trial=%d: missing %q in\n%s", r.renderer, seed1, seed2, trial, r.contains, r.msg.Content)
			}
		}
	}
}

// randomRoster returns four members with fresh user IDs and display names
// that mix mention tokens with other text.
func randomRoster(rng *rand.Rand, trial int) attendance.Roster {
	tokens := []string{"@everyone", "@here", "<@999999999999999999>", "<@!999999999999999999>", "<@&999999999999999999>", ""}
	runes := []rune("あ🙂<@!&>#*01AZ")
	roster := testRoster()
	for i := range roster.Members {
		var name strings.Builder
		name.WriteRune(runes[rng.IntN(len(runes))])
		name.WriteString(tokens[rng.IntN(len(tokens))])
		for range rng.IntN(8) {
			name.WriteRune(runes[rng.IntN(len(runes))])
		}
		roster.Members[i].UserID = attendance.MemberID(strconv.FormatInt(300_000_000_000_000_000+int64(trial*len(roster.Members)+i), 10))
		roster.Members[i].DisplayName = name.String()
	}
	return roster
}

// renderedMessage is one rendered message and what its contract allows.
type renderedMessage struct {
	renderer string
	msg      discord.Message
	mentions discord.Mentions
	// answerSuffix follows every member's name in the answer lines; empty
	// when the message lists no answers.
	answerSuffix string
	// contains is text the message must show verbatim.
	contains string
}

// renderEveryMessage renders each message that shows display names or pings
// members, with actor as the member who stopped the week or cancelled.
func renderEveryMessage(t *testing.T, roster attendance.Roster, actor attendance.Member) []renderedMessage {
	t.Helper()
	session := askingSession(t, "2026-04-24")
	now := jst2026(time.April, 24, 20, 0)
	stoppedAt := jst2026(time.April, 21, 20, 0)
	start := jst2026(time.April, 24, 23, 0)
	week := attendance.WeekKeyFromTime(now)
	view := attendance.SessionView{Session: session}

	decided := attendance.NoticePayload{Kind: attendance.NoticeKindDecided, SessionID: session.ID, StartAt: &start}
	reminder := attendance.NoticePayload{Kind: attendance.NoticeKindReminder, SessionID: session.ID, StartAt: &start}
	for _, m := range roster.Members {
		decided.Participants = append(decided.Participants, attendance.NoticeParticipant{MemberID: m.UserID, Choice: attendance.ChoiceT2300})
		reminder.Participants = append(reminder.Participants, attendance.NoticeParticipant{MemberID: m.UserID})
	}
	render := func(p attendance.NoticePayload) discord.Message {
		t.Helper()
		msg, ok := ui.RenderNotice(p, roster)
		if !ok {
			t.Fatalf("RenderNotice rejected valid %s payload %+v", p.Kind, p)
		}
		return msg
	}
	status := ui.RenderStatus(now, attendance.StatusSnapshot{
		Week:           week,
		WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, DisabledAt: &stoppedAt, DisabledBy: actor.UserID},
		ActiveSession:  &view,
	}, roster)

	members := discord.MentionUsers(roster.UserIDs()...)
	return []renderedMessage{
		{
			renderer: "initial ask", mentions: members, answerSuffix: " : 未回答",
			msg: render(attendance.NoticePayload{Kind: attendance.NoticeKindAsk, SessionID: session.ID, CandidateDate: session.CandidateDate.String()}),
		},
		{renderer: "public ask", msg: ui.RenderAskMessage(view, roster), mentions: members, answerSuffix: " : 未回答"},
		{renderer: "decided notice", msg: render(decided), mentions: members, answerSuffix: " : 23:00"},
		{renderer: "reminder notice", msg: render(reminder), mentions: members},
		{
			renderer: "cancelled notice", mentions: members,
			msg: render(attendance.NoticePayload{Kind: attendance.NoticeKindCancelled, SessionID: session.ID, CancelReason: attendance.CancelReasonDeadlineUnanswered}),
		},
		{
			renderer: "postponed notice", mentions: discord.MentionNone(),
			msg: render(attendance.NoticePayload{Kind: attendance.NoticeKindPostponed, SessionID: session.ID, CancelReason: attendance.CancelReasonAbsent}),
		},
		{
			renderer: "manual cancel notice", mentions: members, contains: "（実行: " + actor.DisplayName + "）",
			msg: render(attendance.NoticePayload{Kind: attendance.NoticeKindManualCancelled, SessionID: session.ID, CandidateDate: session.CandidateDate.String(), ActorUserID: actor.UserID}),
		},
		{
			renderer: "weekly stop notice", mentions: discord.MentionUsers(string(actor.UserID)),
			msg: render(attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: week.String(), ActorUserID: actor.UserID}),
		},
		{renderer: "private status", msg: status, mentions: discord.MentionNone(), answerSuffix: " : 未回答", contains: "停止済み（実行: " + actor.DisplayName + "）"},
	}
}
