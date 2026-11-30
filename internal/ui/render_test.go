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

const testSessionID = "11111111-2222-4333-8444-555555555555"

func testRoster() attendance.Roster {
	return attendance.Roster{Members: []attendance.Member{
		{UserID: "323456789012345678", DisplayName: "メンバーA", Index: 0},
		{UserID: "423456789012345678", DisplayName: "メンバーB", Index: 1},
		{UserID: "523456789012345678", DisplayName: "メンバーC", Index: 2},
		{UserID: "623456789012345678", DisplayName: "メンバーD", Index: 3},
	}}
}

func jst2026(month time.Month, day, hour, minute int) time.Time {
	return time.Date(2026, month, day, hour, minute, 0, 0, attendance.JST)
}

func askingSession(t *testing.T, date string) attendance.Session {
	t.Helper()
	d, err := attendance.ParseDate(date)
	if err != nil {
		t.Fatal(err)
	}
	return attendance.Session{
		ID:            testSessionID,
		LegacyID:      testSessionID,
		CandidateDate: d,
		Source:        attendance.SourceManual,
		Status:        attendance.StatusAsking,
		DeadlineAt:    attendance.DeadlineOf(d),
	}
}

func answers(roster attendance.Roster, choices ...attendance.Choice) []attendance.Response {
	out := make([]attendance.Response, 0, len(choices))
	for i, c := range choices {
		if c != "" {
			out = append(out, attendance.Response{MemberID: roster.Members[i].UserID, Choice: c})
		}
	}
	return out
}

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

func TestDisplayNamesCannotChangeMentionTargets(t *testing.T) {
	t.Parallel()
	const seed1, seed2 = 23, 71
	//nolint:gosec // reproducible synthetic display names, not security-sensitive randomness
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
		initial, ok := ui.RenderInitialAsk(payload, roster)
		if !ok {
			t.Fatal("valid initial ask rejected")
		}
		statusMsg := ui.RenderStatus(now, snap, roster)
		if !strings.Contains(statusMsg.Content, "停止済み（実行: "+actor.DisplayName+"）") {
			t.Fatalf("private status seed=(%d,%d) trial=%d: missing weekly stop actor %q", seed1, seed2, trial, actor.DisplayName)
		}
		membersOnly := discord.MentionUsers(ids[:]...)
		for _, tc := range []struct {
			renderer string
			msg      discord.Message
			want     discord.Mentions
		}{
			{"initial ask", initial, membersOnly},
			{"public ask", ui.RenderAskMessage(view, roster), membersOnly},
			{"private status", statusMsg, discord.MentionNone()},
		} {
			if !reflect.DeepEqual(tc.msg.Mentions, tc.want) {
				t.Fatalf("%s seed=(%d,%d) trial=%d names=%q: mentions=%+v, want %+v", tc.renderer, seed1, seed2, trial, names, tc.msg.Mentions, tc.want)
			}
			for _, name := range names {
				if !strings.Contains(tc.msg.Content, "- "+name+" : 未回答") {
					t.Fatalf("%s seed=(%d,%d) trial=%d: missing answer line for %q", tc.renderer, seed1, seed2, trial, name)
				}
			}
		}
	}
}

func TestRenderStatus(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	now := jst2026(time.November, 27, 10, 5).Add(42 * time.Second)
	week := attendance.WeekKeyFromTime(now)
	stoppedAt := jst2026(time.November, 24, 20, 0)
	friday, _ := attendance.ParseDate("2026-11-27")
	thursday, _ := attendance.ParseDate("2026-11-26")
	start := jst2026(time.November, 26, 23, 0)
	reminder := start.Add(-attendance.ReminderLead)

	tests := []struct {
		name string
		snap attendance.StatusSnapshot
		want []string
	}{
		{
			name: "nothing this week",
			snap: attendance.StatusSnapshot{Week: week},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 未作成",
				"進行中の募集: なし",
			},
		},
		{
			name: "stopped by a member",
			snap: attendance.StatusSnapshot{Week: week, WeeklySchedule: &attendance.WeeklySchedule{
				WeekKey: week, DisabledAt: &stoppedAt, DisabledBy: roster.Members[1].UserID,
			}},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 停止済み（実行: メンバーB）",
				"進行中の募集: なし",
			},
		},
		{
			name: "stopped by the old bot without an actor",
			snap: attendance.StatusSnapshot{Week: week, WeeklySchedule: &attendance.WeeklySchedule{
				WeekKey: week, DisabledAt: &stoppedAt,
			}},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 停止済み（実行者不明）",
				"進行中の募集: なし",
			},
		},
		{
			name: "created and asking",
			snap: attendance.StatusSnapshot{
				Week:           week,
				WeeklySchedule: &attendance.WeeklySchedule{WeekKey: week, AutoSessionID: testSessionID},
				ActiveSession: &attendance.SessionView{
					Session: attendance.Session{
						ID: testSessionID, CandidateDate: friday, Source: attendance.SourceWeeklyAuto,
						Status: attendance.StatusAsking, DeadlineAt: attendance.DeadlineOf(friday),
					},
					Responses: answers(roster, attendance.ChoiceT2200, attendance.ChoiceAbsent),
				},
			},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 作成済み",
				"進行中の募集: 2026-11-27(金) 金曜自動募集・回答受付中（締切 21:30）",
				"回答状況",
				"- メンバーA : 22:00",
				"- メンバーB : 今回は欠席",
				"- メンバーC : 未回答",
				"- メンバーD : 未回答",
			},
		},
		{
			name: "decided manual session",
			snap: attendance.StatusSnapshot{
				Week: week,
				ActiveSession: &attendance.SessionView{
					Session: attendance.Session{
						ID: testSessionID, CandidateDate: thursday, Source: attendance.SourceManual,
						Status: attendance.StatusDecided, DeadlineAt: attendance.DeadlineOf(thursday),
						DecidedStartAt: &start, ReminderAt: &reminder,
					},
					Responses: answers(roster, attendance.ChoiceT2200, attendance.ChoiceT2300, attendance.ChoiceT2230, attendance.ChoiceT2200),
				},
			},
			want: []string{
				"📋 出欠確認の状態",
				"現在時刻: 2026-11-27(金) 10:05 JST",
				"今週（2026-W48）の金曜自動募集: 未作成",
				"進行中の募集: 2026-11-26(木) 手動募集・開催確定 23:00 開始（リマインド 22:45）",
				"回答状況",
				"- メンバーA : 22:00",
				"- メンバーB : 23:00",
				"- メンバーC : 22:30",
				"- メンバーD : 22:00",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := ui.RenderStatus(now.UTC(), tc.snap, roster)
			if want := strings.Join(tc.want, "\n"); msg.Content != want {
				t.Errorf("content =\n%s\nwant\n%s", msg.Content, want)
			}
			if !reflect.DeepEqual(msg.Mentions, discord.MentionNone()) || len(msg.Buttons) != 0 {
				t.Errorf("status reply must have no mentions or buttons: %+v", msg)
			}
		})
	}
}

func TestRejectMessages(t *testing.T) {
	t.Parallel()
	reasons := []ui.RejectReason{
		ui.RejectWrongGuild, ui.RejectWrongChannel, ui.RejectNotMember,
		ui.RejectInvalidButton, ui.RejectUnknownCommand, ui.RejectUnavailable,
	}
	seen := map[string]ui.RejectReason{}
	for _, reason := range reasons {
		msg := ui.RejectMessage(reason)
		if msg.Content == "" || !reflect.DeepEqual(msg.Mentions, discord.MentionNone()) || len(msg.Buttons) != 0 {
			t.Errorf("%s: reject message %+v must be plain text without mentions or buttons", reason, msg)
		}
		if prev, dup := seen[msg.Content]; dup {
			t.Errorf("%s and %s share the text %q", reason, prev, msg.Content)
		}
		seen[msg.Content] = reason
	}
	for _, msg := range []discord.Message{ui.TryAgainLaterMessage(), ui.UncertainOutcomeMessage(), ui.ReadFailedMessage(), ui.BusyMessage()} {
		if msg.Content == "" || !reflect.DeepEqual(msg.Mentions, discord.MentionNone()) || len(msg.Buttons) != 0 {
			t.Errorf("message %+v must be plain text without mentions or buttons", msg)
		}
	}
	for _, kind := range []attendance.OutcomeKind{
		attendance.OutcomeAccepted,
		attendance.OutcomeRejectedNotFound,
		attendance.OutcomeRejectedNotActive,
		attendance.OutcomeRejectedExpired,
		attendance.OutcomeRejectedStaleMsg,
		attendance.OutcomeRejectedPendingMsg,
		attendance.OutcomeRejectedConflict,
		attendance.OutcomeRejectedAlreadySet,
		attendance.OutcomeKind("unexpected"),
	} {
		msg := ui.CommandOutcomeMessage(kind)
		if msg.Content == "" || !reflect.DeepEqual(msg.Mentions, discord.MentionNone()) || len(msg.Buttons) != 0 {
			t.Errorf("CommandOutcomeMessage(%q) = %+v must be plain text without mentions or buttons", kind, msg)
		}
	}
}

func TestRenderInitialAsk(t *testing.T) {
	t.Parallel()
	roster := testRoster()

	got, ok := ui.RenderInitialAsk(attendance.NoticePayload{
		Kind:          attendance.NoticeKindAsk,
		SessionID:     testSessionID,
		CandidateDate: "2026-11-27",
	}, roster)
	if !ok {
		t.Fatal("RenderInitialAsk rejected valid payload")
	}
	want := ui.RenderAskMessage(attendance.SessionView{Session: askingSession(t, "2026-11-27")}, roster)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RenderInitialAsk =\n%+v\nwant\n%+v", got, want)
	}

	for name, bad := range map[string]attendance.NoticePayload{
		"missing date":       {Kind: attendance.NoticeKindAsk, SessionID: testSessionID},
		"invalid date":       {Kind: attendance.NoticeKindAsk, SessionID: testSessionID, CandidateDate: "2026-02-30"},
		"non-canonical uuid": {Kind: attendance.NoticeKindAsk, SessionID: "11111111-2222-4333-8444-AAAAAAAAAAAA", CandidateDate: "2026-11-27"},
		"wrong kind":         {Kind: attendance.NoticeKindReminder, SessionID: testSessionID, CandidateDate: "2026-11-27"},
	} {
		if _, ok := ui.RenderInitialAsk(bad, roster); ok {
			t.Errorf("%s: RenderInitialAsk accepted invalid payload %+v", name, bad)
		}
	}
}

func TestParseCommand(t *testing.T) {
	t.Parallel()
	for _, def := range ui.SlashCommands() {
		if got, ok := ui.ParseCommand(def.Name); !ok || string(got) != def.Name {
			t.Errorf("ParseCommand(%q) = %q, %v", def.Name, got, ok)
		}
	}
	for _, name := range []string{"", "Status", "skip", "cancel-week"} {
		if _, ok := ui.ParseCommand(name); ok {
			t.Errorf("ParseCommand(%q) accepted an unknown command", name)
		}
	}
}

func TestRenderEventNotices(t *testing.T) {
	t.Parallel()
	roster := testRoster()
	start := jst2026(time.April, 24, 23, 0).UTC()
	p := attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindDecided, StartAt: &start}
	for i, c := range []attendance.Choice{attendance.ChoiceT2230, attendance.ChoiceT2300, attendance.ChoiceT2200, attendance.ChoiceT2230} {
		p.Participants = append(p.Participants, attendance.NoticeParticipant{MemberID: roster.Members[i].UserID, Choice: c})
	}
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
	p.Participants[0].MemberID = p.Participants[1].MemberID
	if _, ok := ui.RenderNotice(p, roster); ok {
		t.Fatal("rendered a reminder with duplicated participants")
	}
	p = attendance.NoticePayload{SessionID: testSessionID, Kind: attendance.NoticeKindCancelled, CancelReason: attendance.CancelReasonDeadlineUnanswered}
	check("🛑 21:30 までに4人分の回答がそろわなかったため、今回はお流れです。")
	p.CancelReason = attendance.CancelReasonSaturdayCancelled
	check("🛑 土曜回も予定がそろわなかったため、この回はお流れです。")
}
