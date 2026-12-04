package ui_test

import (
	"reflect"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

func TestRenderEventNotices(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	start := jst2026(time.April, 24, 23, 0).UTC()
	baseParticipants := func() []attendance.NoticeParticipant {
		choices := []attendance.Choice{attendance.ChoiceT2230, attendance.ChoiceT2300, attendance.ChoiceT2200, attendance.ChoiceT2230}
		out := make([]attendance.NoticeParticipant, len(choices))
		for i, c := range choices {
			out[i] = attendance.NoticeParticipant{MemberID: roster.Members[i].UserID, Choice: c}
		}
		return out
	}
	p := attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindDecided, StartAt: &start, Participants: baseParticipants()}
	const prefix = "<@323456789012345678> <@423456789012345678> <@523456789012345678> <@623456789012345678>\n"
	check := func(want string) {
		t.Helper()
		msg, ok := ui.RenderNotice(p, roster)
		if !ok || msg.Content != prefix+want || len(msg.Buttons) != 0 || !reflect.DeepEqual(msg.Mentions, discord.MentionUsers(roster.UserIDs()...)) {
			t.Fatalf("notice %+v, %t, want %q with four mentions", msg, ok, want)
		}
	}
	check("🎉 桃鉄1年勝負、開催です！\n\n開始: 23:00\n回答内訳:\n- メンバーA : 22:30\n- メンバーB : 23:00\n- メンバーC : 22:00\n- メンバーD : 22:30")
	p.Kind = attendance.NoticeKindReminder
	check("⏰ 15分後に開始です（23:00 開始）")

	// Delayed delivery cannot ping a replacement for one of the original four.
	changed := testRoster()
	changed.Members[0].UserID = "723456789012345678"
	if msg, ok := ui.RenderNotice(p, changed); !ok || !reflect.DeepEqual(msg.Mentions, discord.MentionUsers(roster.UserIDs()[1:]...)) {
		t.Fatalf("mentions after roster change: %+v, %t", msg.Mentions, ok)
	}
	// If none of the original four remain in the roster, allowlist stays MentionNone.
	if msg, ok := ui.RenderNotice(p, attendance.Roster{}); !ok || !reflect.DeepEqual(msg.Mentions, discord.MentionNone()) {
		t.Fatalf("mentions with empty roster: %+v, %t", msg.Mentions, ok)
	}

	p = attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonDeadlineUnanswered}
	check("🛑 21:30 までに4人分の回答がそろわなかったため、今回はお流れです。")
	p.CancelReason = attendance.CancelReasonSaturdayCancelled
	check("🛑 土曜回も予定がそろわなかったため、この回はお流れです。")

	p.CancelReason = attendance.CancelReasonAbsent
	check("🛑 今回は予定がそろわなかったため、お流れです。")
	p = attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindManualCancelled, CandidateDate: "2026-04-24", ActorUserID: roster.Members[0].UserID}
	check("🛑 2026-04-24(金) の募集をキャンセルしました（実行: メンバーA）")
	p.ActorUserID = "7"
	check("🛑 2026-04-24(金) の募集をキャンセルしました（実行: <@7>）")

	for _, tc := range []struct {
		name         string
		payload      attendance.NoticePayload
		wantContent  string
		wantMentions discord.Mentions
	}{
		{
			name:         "postponed by absence has no mentions",
			payload:      attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindPostponed, CancelReason: attendance.CancelReasonAbsent},
			wantContent:  "🛑 今回は予定がそろわなかったため、お流れです。",
			wantMentions: discord.MentionNone(),
		},
		{
			name:         "postponed by deadline has no mentions",
			payload:      attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindPostponed, CancelReason: attendance.CancelReasonDeadlineUnanswered},
			wantContent:  "🛑 21:30 までに4人分の回答がそろわなかったため、今回はお流れです。",
			wantMentions: discord.MentionNone(),
		},
		{
			name:         "weekly stop mentions only actor in roster",
			payload:      attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W17", ActorUserID: roster.Members[1].UserID},
			wantContent:  "🛑 2026-W17 の金曜自動募集はお休みです。手動募集は利用できます。（実行: <@" + string(roster.Members[1].UserID) + ">）",
			wantMentions: discord.MentionUsers(string(roster.Members[1].UserID)),
		},
		{
			name:         "weekly stop drops mention if actor left roster",
			payload:      attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W17", ActorUserID: "7"},
			wantContent:  "🛑 2026-W17 の金曜自動募集はお休みです。手動募集は利用できます。（実行: <@7>）",
			wantMentions: discord.MentionNone(),
		},
	} {
		msg, ok := ui.RenderNotice(tc.payload, roster)
		if !ok || msg.Content != tc.wantContent || !reflect.DeepEqual(msg.Mentions, tc.wantMentions) || len(msg.Buttons) != 0 {
			t.Fatalf("%s: got (%+v, %t), want content %q mentions %+v", tc.name, msg, ok, tc.wantContent, tc.wantMentions)
		}
	}

	zeroTime := time.Time{}
	dupParticipants := baseParticipants()
	dupParticipants[0].MemberID = dupParticipants[1].MemberID
	leadingZero := baseParticipants()
	leadingZero[0].MemberID = "0323456789012345678"
	absentChoice := baseParticipants()
	absentChoice[0].Choice = attendance.ChoiceAbsent
	for name, bad := range map[string]attendance.NoticePayload{
		"nil start":                {SessionID: testSessionID, Kind: attendance.NoticeKindReminder, Participants: baseParticipants()},
		"zero start":               {SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &zeroTime, Participants: baseParticipants()},
		"wrong count":              {SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &start, Participants: baseParticipants()[:3]},
		"duplicate participant":    {SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &start, Participants: dupParticipants},
		"leading zero id":          {SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &start, Participants: leadingZero},
		"absent in decided":        {SessionID: testSessionID, Kind: attendance.NoticeKindDecided, StartAt: &start, Participants: absentChoice},
		"bad legacy id":            {SessionID: testSessionID, LegacyID: "bad", Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonDeadlineUnanswered},
		"invalid weekly actor":     {Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W48", ActorUserID: "@everyone"},
		"invalid weekly key":       {Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W99", ActorUserID: "42"},
		"weekly stop with session": {Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W48", ActorUserID: "42", SessionID: testSessionID},
		"postponed Saturday":       {Kind: attendance.NoticeKindPostponed, SessionID: testSessionID, CancelReason: attendance.CancelReasonSaturdayCancelled},
		"empty cancel reason":      {SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonNone},
		"missing cancel date":      {SessionID: testSessionID, Kind: attendance.NoticeKindManualCancelled, ActorUserID: "42"},
		"invalid cancel actor":     {SessionID: testSessionID, Kind: attendance.NoticeKindManualCancelled, CandidateDate: "2026-04-24", ActorUserID: "@everyone"},
		"manual cancel reason":     {SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonManualCancelled},
	} {
		if _, ok := ui.RenderNotice(bad, roster); ok {
			t.Errorf("%s: RenderNotice accepted invalid payload %+v", name, bad)
		}
	}
}
