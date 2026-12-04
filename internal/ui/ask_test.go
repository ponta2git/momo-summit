package ui_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

func TestRenderAskMessageMatchesRequirementsLayout(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	view := attendance.SessionView{
		Session: askingSession(t, "2026-04-24"),
		// Response rows can arrive in a different order from the configured roster.
		Responses: []attendance.Response{
			{MemberID: roster.Members[2].UserID, Choice: attendance.ChoiceAbsent},
			{MemberID: roster.Members[0].UserID, Choice: attendance.ChoiceT2230},
		},
	}

	msg := ui.RenderAskMessage(view, roster)

	want := strings.Join([]string{
		"<@323456789012345678> <@423456789012345678> <@523456789012345678> <@623456789012345678>",
		"🎲 桃鉄1年勝負、出欠確認です",
		"",
		"開催候補日: 2026-04-24(金) 22:00 以降",
		"回答締切:   21:30",
		"ボタン:     参加できる一番早い時間を選んでください",
		"補足:       23:00 を選ぶと 23:00/23:30 に参加できるものとして集計します",
		"予定が合わない場合は「今回は欠席」を選んでください（今回はお流れになります）",
		"",
		"回答状況",
		"- メンバーA : 22:30",
		"- メンバーB : 未回答",
		"- メンバーC : 今回は欠席",
		"- メンバーD : 未回答",
	}, "\n")
	if msg.Content != want {
		t.Errorf("content =\n%s\nwant\n%s", msg.Content, want)
	}
	if !reflect.DeepEqual(msg.Mentions, discord.MentionUsers(roster.UserIDs()...)) {
		t.Errorf("mentions = %+v, want the four members", msg.Mentions)
	}
	wantButtons := []discord.Button{
		{CustomID: "ask:" + testSessionID + ":t2200", Label: "22:00", Style: discord.ButtonStyleSecondary},
		{CustomID: "ask:" + testSessionID + ":t2230", Label: "22:30", Style: discord.ButtonStyleSecondary},
		{CustomID: "ask:" + testSessionID + ":t2300", Label: "23:00", Style: discord.ButtonStyleSecondary},
		{CustomID: "ask:" + testSessionID + ":t2330", Label: "23:30", Style: discord.ButtonStyleSecondary},
		{CustomID: "ask:" + testSessionID + ":absent", Label: "今回は欠席", Style: discord.ButtonStyleDanger},
	}
	if !reflect.DeepEqual(msg.Buttons, wantButtons) {
		t.Errorf("buttons = %+v, want %+v", msg.Buttons, wantButtons)
	}
	for _, b := range msg.Buttons {
		if _, err := ui.ParseCustomID(b.CustomID); err != nil {
			t.Errorf("button custom_id %q does not parse: %v", b.CustomID, err)
		}
	}
}

func TestRenderAskMessageFooterAndButtons(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	start := jst2026(time.April, 24, 23, 0)
	allTimes := answers(roster, attendance.ChoiceT2230, attendance.ChoiceT2300, attendance.ChoiceT2200, attendance.ChoiceT2230)

	tests := []struct {
		name      string
		status    attendance.Status
		reason    attendance.CancelReason
		decided   bool
		responses []attendance.Response
		footer    string
		disabled  bool
	}{
		{name: "partial answers", status: attendance.StatusAsking, responses: allTimes[:3]},
		{name: "all four chose a time", status: attendance.StatusAsking, responses: allTimes, footer: "いまの見込み: 23:00 開始（21:30 に確定）"},
		{
			name:      "an absent answer has no tentative start",
			status:    attendance.StatusAsking,
			responses: answers(roster, attendance.ChoiceT2230, attendance.ChoiceAbsent, attendance.ChoiceT2200, attendance.ChoiceT2230),
		},
		{name: "decided", status: attendance.StatusDecided, decided: true, responses: allTimes, footer: "✅ みんなの回答がそろいました。23:00 開始で確定です", disabled: true},
		{name: "held", status: attendance.StatusCompleted, decided: true, responses: allTimes, footer: "✅ みんなの回答がそろいました。23:00 開始で確定です", disabled: true},
		{name: "cancelled after deciding", status: attendance.StatusCompleted, reason: attendance.CancelReasonManualCancelled, decided: true, footer: "🛑 この募集はキャンセルされました", disabled: true},
		{name: "cancelled while asking", status: attendance.StatusCompleted, reason: attendance.CancelReasonManualCancelled, footer: "🛑 この募集はキャンセルされました", disabled: true},
		{name: "absent", status: attendance.StatusCompleted, reason: attendance.CancelReasonAbsent, footer: "🛑 今回はお流れです。回答は締め切りました", disabled: true},
		{name: "unanswered", status: attendance.StatusCompleted, reason: attendance.CancelReasonDeadlineUnanswered, footer: "🛑 今回はお流れです。回答は締め切りました", disabled: true},
		{name: "Saturday cancelled", status: attendance.StatusCompleted, reason: attendance.CancelReasonSaturdayCancelled, footer: "🛑 今回はお流れです。回答は締め切りました", disabled: true},
		{name: "postponed to Saturday", status: attendance.StatusPostponed, reason: attendance.CancelReasonAbsent, footer: "🛑 今回はお流れです。土曜回の出欠確認を送ります", disabled: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := askingSession(t, "2026-04-24")
			s.Status = tc.status
			s.CancelReason = tc.reason
			if tc.decided {
				s.DecidedStartAt = &start
			}
			msg := ui.RenderAskMessage(attendance.SessionView{Session: s, Responses: tc.responses}, roster)

			lines := strings.Split(msg.Content, "\n")
			last := lines[len(lines)-1]
			if tc.footer == "" {
				if !strings.HasPrefix(last, "- メンバーD : ") {
					t.Errorf("unexpected footer %q", last)
				}
			} else if last != tc.footer || lines[len(lines)-2] != "" {
				t.Errorf("footer = %q, want %q after a blank line", last, tc.footer)
			}
			if len(msg.Buttons) != 5 {
				t.Fatalf("buttons = %d, want 5", len(msg.Buttons))
			}
			for _, b := range msg.Buttons {
				if b.Disabled != tc.disabled {
					t.Errorf("button %s disabled = %v, want %v", b.Label, b.Disabled, tc.disabled)
				}
			}
		})
	}
}

func TestRenderAskMessageKeepsDisplayNamesInert(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	roster.Members[0].DisplayName = "@everyone <@&1> <@999999999999999999>"
	msg := ui.RenderAskMessage(attendance.SessionView{Session: askingSession(t, "2026-04-24")}, roster)

	if !strings.Contains(msg.Content, "- @everyone <@&1> <@999999999999999999> : 未回答") {
		t.Errorf("display name not shown verbatim:\n%s", msg.Content)
	}
	// Only the four configured users may be pinged; the display name cannot
	// widen the allow list.
	if !reflect.DeepEqual(msg.Mentions, discord.MentionUsers(roster.UserIDs()...)) {
		t.Errorf("mentions = %+v", msg.Mentions)
	}
}

func TestRenderInitialAsk(t *testing.T) {
	t.Parallel()
	roster := testRoster()

	got, ok := ui.RenderNotice(attendance.NoticePayload{
		Kind:          attendance.NoticeKindAsk,
		SessionID:     testSessionID,
		CandidateDate: "2026-11-27",
	}, roster)
	if !ok {
		t.Fatal("RenderNotice rejected valid ask payload")
	}
	want := ui.RenderAskMessage(attendance.SessionView{Session: askingSession(t, "2026-11-27")}, roster)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RenderNotice(ask) =\n%+v\nwant\n%+v", got, want)
	}

	for name, bad := range map[string]attendance.NoticePayload{
		"missing date":             {Kind: attendance.NoticeKindAsk, SessionID: testSessionID},
		"invalid date":             {Kind: attendance.NoticeKindAsk, SessionID: testSessionID, CandidateDate: "2026-02-30"},
		"non-canonical uuid":       {Kind: attendance.NoticeKindAsk, SessionID: "11111111-2222-4333-8444-AAAAAAAAAAAA", CandidateDate: "2026-11-27"},
		"non-canonical legacy":     {Kind: attendance.NoticeKindAsk, SessionID: testSessionID, LegacyID: "not-a-uuid", CandidateDate: "2026-11-27"},
		"postponed missing reason": {Kind: attendance.NoticeKindPostponed, SessionID: testSessionID, CandidateDate: "2026-11-27"},
		"unknown kind":             {Kind: attendance.NoticeKind("unknown"), SessionID: testSessionID, CandidateDate: "2026-11-27"},
		"reminder missing time":    {Kind: attendance.NoticeKindReminder, SessionID: testSessionID, CandidateDate: "2026-11-27"},
	} {
		if _, ok := ui.RenderNotice(bad, roster); ok {
			t.Errorf("%s: RenderNotice accepted invalid payload %+v", name, bad)
		}
	}
}
