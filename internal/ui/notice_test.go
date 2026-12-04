package ui_test

import (
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

// participants returns the four test members with their decided choices.
func participants(roster attendance.Roster) []attendance.NoticeParticipant {
	choices := []attendance.Choice{attendance.ChoiceT2230, attendance.ChoiceT2300, attendance.ChoiceT2200, attendance.ChoiceT2230}
	out := make([]attendance.NoticeParticipant, len(choices))
	for i, c := range choices {
		out[i] = attendance.NoticeParticipant{MemberID: roster.Members[i].UserID, Choice: c}
	}
	return out
}

// TestRenderNotice pins the whole message of each valid notice: the text
// docs/requirements.md gives and who it may ping.
func TestRenderNotice(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	start := jst2026(time.April, 24, 23, 0).UTC()
	// The first line pings the four members by mention.
	const ping = "<@323456789012345678> <@423456789012345678> <@523456789012345678> <@623456789012345678>\n"
	four := discord.MentionUsers(roster.UserIDs()...)
	replaced := testRoster()
	replaced.Members[0].UserID = "723456789012345678"
	reminder := attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &start, Participants: participants(roster)}

	tests := []struct {
		name    string
		payload attendance.NoticePayload
		roster  *attendance.Roster // testRoster when nil.
		want    discord.Message
	}{
		{
			name:    "decided",
			payload: attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindDecided, StartAt: &start, Participants: participants(roster)},
			want: discord.Message{
				Content:  ping + "🎉 桃鉄1年勝負、開催です！\n\n開始: 23:00\n回答内訳:\n- メンバーA : 22:30\n- メンバーB : 23:00\n- メンバーC : 22:00\n- メンバーD : 22:30",
				Mentions: four,
			},
		},
		{
			name:    "reminder",
			payload: reminder,
			want:    discord.Message{Content: ping + "⏰ 15分後に開始です（23:00 開始）", Mentions: four},
		},
		{
			// Delayed delivery cannot ping a replacement for one of the original four.
			name:    "reminder after a member was replaced",
			payload: reminder,
			roster:  &replaced,
			want:    discord.Message{Content: ping + "⏰ 15分後に開始です（23:00 開始）", Mentions: discord.MentionUsers(roster.UserIDs()[1:]...)},
		},
		{
			name:    "reminder when none of the four remain",
			payload: reminder,
			roster:  &attendance.Roster{},
			want:    discord.Message{Content: ping + "⏰ 15分後に開始です（23:00 開始）", Mentions: discord.MentionNone()},
		},
		{
			name:    "cancelled by deadline",
			payload: attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonDeadlineUnanswered},
			want:    discord.Message{Content: ping + "🛑 21:30 までに4人分の回答がそろわなかったため、今回はお流れです。", Mentions: four},
		},
		{
			name:    "Saturday cancelled",
			payload: attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonSaturdayCancelled},
			want:    discord.Message{Content: ping + "🛑 土曜回も予定がそろわなかったため、この回はお流れです。", Mentions: four},
		},
		{
			name:    "cancelled by absence",
			payload: attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonAbsent},
			want:    discord.Message{Content: ping + "🛑 今回は予定がそろわなかったため、お流れです。", Mentions: four},
		},
		{
			name:    "manual cancel names a member",
			payload: attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindManualCancelled, CandidateDate: "2026-04-24", ActorUserID: roster.Members[0].UserID},
			want:    discord.Message{Content: ping + "🛑 2026-04-24(金) の募集をキャンセルしました（実行: メンバーA）", Mentions: four},
		},
		{
			name:    "manual cancel by someone outside the roster",
			payload: attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindManualCancelled, CandidateDate: "2026-04-24", ActorUserID: "7"},
			want:    discord.Message{Content: ping + "🛑 2026-04-24(金) の募集をキャンセルしました（実行: <@7>）", Mentions: four},
		},
		{
			name:    "postponed by absence has no mentions",
			payload: attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindPostponed, CancelReason: attendance.CancelReasonAbsent},
			want:    discord.Message{Content: "🛑 今回は予定がそろわなかったため、お流れです。", Mentions: discord.MentionNone()},
		},
		{
			name:    "postponed by deadline has no mentions",
			payload: attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindPostponed, CancelReason: attendance.CancelReasonDeadlineUnanswered},
			want:    discord.Message{Content: "🛑 21:30 までに4人分の回答がそろわなかったため、今回はお流れです。", Mentions: discord.MentionNone()},
		},
		{
			name:    "weekly stop mentions only actor in roster",
			payload: attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W17", ActorUserID: roster.Members[1].UserID},
			want: discord.Message{
				Content:  "🛑 2026-W17 の金曜自動募集はお休みです。手動募集は利用できます。（実行: <@423456789012345678>）",
				Mentions: discord.MentionUsers("423456789012345678"),
			},
		},
		{
			name:    "weekly stop drops mention if actor left roster",
			payload: attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W17", ActorUserID: "7"},
			want:    discord.Message{Content: "🛑 2026-W17 の金曜自動募集はお休みです。手動募集は利用できます。（実行: <@7>）", Mentions: discord.MentionNone()},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := roster
			if tc.roster != nil {
				r = *tc.roster
			}
			got, ok := ui.RenderNotice(tc.payload, r)
			if !ok {
				t.Fatalf("RenderNotice rejected valid payload %+v", tc.payload)
			}
			assertMessage(t, got, tc.want)
		})
	}
}

// TestRenderNoticeRejectsInvalidPayloads checks that a payload breaking the
// notice contract renders nothing rather than a wrong post.
func TestRenderNoticeRejectsInvalidPayloads(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	start := jst2026(time.April, 24, 23, 0).UTC()
	zeroTime := time.Time{}
	dupParticipants := participants(roster)
	dupParticipants[0].MemberID = dupParticipants[1].MemberID
	leadingZero := participants(roster)
	leadingZero[0].MemberID = "0323456789012345678"
	absentChoice := participants(roster)
	absentChoice[0].Choice = attendance.ChoiceAbsent

	tests := []struct {
		name    string
		payload attendance.NoticePayload
	}{
		{"nil start", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindReminder, Participants: participants(roster)}},
		{"zero start", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &zeroTime, Participants: participants(roster)}},
		{"wrong count", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &start, Participants: participants(roster)[:3]}},
		{"duplicate participant", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &start, Participants: dupParticipants}},
		{"leading zero id", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindReminder, StartAt: &start, Participants: leadingZero}},
		{"absent in decided", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindDecided, StartAt: &start, Participants: absentChoice}},
		{"bad legacy id", attendance.NoticePayload{SessionID: testSessionID, LegacyID: "bad", Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonDeadlineUnanswered}},
		{"invalid weekly actor", attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W48", ActorUserID: "@everyone"}},
		{"invalid weekly key", attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W99", ActorUserID: "42"}},
		{"weekly stop with session", attendance.NoticePayload{Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: "2026-W48", ActorUserID: "42", SessionID: testSessionID}},
		{"postponed Saturday", attendance.NoticePayload{Kind: attendance.NoticeKindPostponed, SessionID: testSessionID, CancelReason: attendance.CancelReasonSaturdayCancelled}},
		{"empty cancel reason", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonNone}},
		{"missing cancel date", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindManualCancelled, ActorUserID: "42"}},
		{"invalid cancel actor", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindManualCancelled, CandidateDate: "2026-04-24", ActorUserID: "@everyone"}},
		{"manual cancel reason", attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonManualCancelled}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, ok := ui.RenderNotice(tc.payload, roster); ok {
				t.Fatalf("RenderNotice accepted invalid payload %+v as %+v", tc.payload, got)
			}
		})
	}
}
