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

func TestDisplayNamesCannotChangeMentionTargets(t *testing.T) {
	t.Parallel()
	const seed1, seed2 = 23, 71
	rng := rand.New(rand.NewPCG(seed1, seed2))
	tokens := []string{"@everyone", "@here", "<@999999999999999999>", "<@!999999999999999999>", "<@&999999999999999999>", ""}
	runes := []rune("あ🙂<@!&>#*01AZ")
	session := askingSession(t, "2026-04-24")
	now := jst2026(time.April, 24, 20, 0)
	stoppedAt := jst2026(time.April, 21, 20, 0)
	week := attendance.WeekKeyFromTime(now)
	payload := attendance.NoticePayload{SessionID: session.ID, CandidateDate: session.CandidateDate.String(), Kind: attendance.NoticeKindAsk}
	for trial := range 256 {
		roster := testRoster()
		var ids [4]string
		var names [4]string
		for i := range roster.Members {
			ids[i] = strconv.FormatInt(300_000_000_000_000_000+int64(trial*len(ids)+i), 10)
			var name strings.Builder
			name.WriteRune(runes[rng.IntN(len(runes))])
			name.WriteString(tokens[rng.IntN(len(tokens))])
			for range rng.IntN(8) {
				name.WriteRune(runes[rng.IntN(len(runes))])
			}
			names[i] = name.String()
			roster.Members[i].UserID = attendance.MemberID(ids[i])
			roster.Members[i].DisplayName = names[i]
		}
		actor := roster.Members[trial%len(roster.Members)]
		view := attendance.SessionView{Session: session}
		snap := attendance.StatusSnapshot{
			Week: week,
			WeeklySchedule: &attendance.WeeklySchedule{
				WeekKey:    week,
				DisabledAt: &stoppedAt,
				DisabledBy: actor.UserID,
			},
			ActiveSession: &view,
		}
		initial, ok := ui.RenderNotice(payload, roster)
		if !ok {
			t.Fatal("valid initial ask rejected")
		}
		start := jst2026(time.April, 24, 23, 0)
		decidedPayload := attendance.NoticePayload{
			Kind:      attendance.NoticeKindDecided,
			SessionID: session.ID,
			StartAt:   &start,
		}
		reminderPayload := attendance.NoticePayload{
			Kind:      attendance.NoticeKindReminder,
			SessionID: session.ID,
			StartAt:   &start,
		}
		for _, m := range roster.Members {
			decidedPayload.Participants = append(decidedPayload.Participants, attendance.NoticeParticipant{MemberID: m.UserID, Choice: attendance.ChoiceT2300})
			reminderPayload.Participants = append(reminderPayload.Participants, attendance.NoticeParticipant{MemberID: m.UserID})
		}
		decidedMsg, ok := ui.RenderNotice(decidedPayload, roster)
		if !ok {
			t.Fatal("valid decided notice rejected")
		}
		reminderMsg, ok := ui.RenderNotice(reminderPayload, roster)
		if !ok {
			t.Fatal("valid reminder notice rejected")
		}
		cancelledMsg, ok := ui.RenderNotice(attendance.NoticePayload{
			Kind:         attendance.NoticeKindCancelled,
			SessionID:    session.ID,
			CancelReason: attendance.CancelReasonDeadlineUnanswered,
		}, roster)
		if !ok {
			t.Fatal("valid cancelled notice rejected")
		}
		postponedMsg, ok := ui.RenderNotice(attendance.NoticePayload{
			Kind:         attendance.NoticeKindPostponed,
			SessionID:    session.ID,
			CancelReason: attendance.CancelReasonAbsent,
		}, roster)
		if !ok {
			t.Fatal("valid postponed notice rejected")
		}
		manualCancelMsg, ok := ui.RenderNotice(attendance.NoticePayload{
			Kind:          attendance.NoticeKindManualCancelled,
			SessionID:     session.ID,
			CandidateDate: session.CandidateDate.String(),
			ActorUserID:   actor.UserID,
		}, roster)
		if !ok {
			t.Fatal("valid manual cancel notice rejected")
		}
		if !strings.Contains(manualCancelMsg.Content, "（実行: "+actor.DisplayName+"）") {
			t.Fatalf("manual cancel seed=(%d,%d) trial=%d: missing actor %q", seed1, seed2, trial, actor.DisplayName)
		}
		weeklyStopMsg, ok := ui.RenderNotice(attendance.NoticePayload{
			Kind:        attendance.NoticeKindWeeklyAskDisabled,
			WeekKey:     week.String(),
			ActorUserID: actor.UserID,
		}, roster)
		if !ok {
			t.Fatal("valid weekly stop notice rejected")
		}
		statusMsg := ui.RenderStatus(now, snap, roster)
		if !strings.Contains(statusMsg.Content, "停止済み（実行: "+actor.DisplayName+"）") {
			t.Fatalf("private status seed=(%d,%d) trial=%d: missing weekly stop actor %q", seed1, seed2, trial, actor.DisplayName)
		}
		membersOnly := discord.MentionUsers(ids[:]...)
		for _, tc := range []struct {
			renderer      string
			msg           discord.Message
			want          discord.Mentions
			answerSuffix  string
			checkAllNames bool
		}{
			{"initial ask", initial, membersOnly, " : 未回答", true},
			{"public ask", ui.RenderAskMessage(view, roster), membersOnly, " : 未回答", true},
			{"decided notice", decidedMsg, membersOnly, " : 23:00", true},
			{"reminder notice", reminderMsg, membersOnly, "", false},
			{"cancelled notice", cancelledMsg, membersOnly, "", false},
			{"postponed notice", postponedMsg, discord.MentionNone(), "", false},
			{"manual cancel notice", manualCancelMsg, membersOnly, "", false},
			{"weekly stop notice", weeklyStopMsg, discord.MentionUsers(string(actor.UserID)), "", false},
			{"private status", statusMsg, discord.MentionNone(), " : 未回答", true},
		} {
			if !reflect.DeepEqual(tc.msg.Mentions, tc.want) {
				t.Fatalf("%s seed=(%d,%d) trial=%d names=%q: mentions=%+v, want %+v", tc.renderer, seed1, seed2, trial, names, tc.msg.Mentions, tc.want)
			}
			if tc.checkAllNames {
				for _, name := range names {
					if !strings.Contains(tc.msg.Content, "- "+name+tc.answerSuffix) {
						t.Fatalf("%s seed=(%d,%d) trial=%d: missing answer line for %q", tc.renderer, seed1, seed2, trial, name)
					}
				}
			}
		}
	}
}
