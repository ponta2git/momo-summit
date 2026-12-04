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

func TestConfirmationMessages(t *testing.T) {
	t.Parallel()
	s := askingSession(t, "2026-04-24")
	s.LegacyID = "22222222-3333-4444-8555-666666666666"

	for _, tc := range []struct {
		name        string
		msg         discord.Message
		wantContent string
		wantKind    ui.CustomActionKind
		wantConfirm string
	}{
		{
			name:        "absent dialog",
			msg:         ui.AbsentConfirmDialog(s),
			wantContent: "2026-04-24(金) の回を欠席しますか？ 確定すると、この回はお流れになります。",
			wantKind:    ui.CustomActionAskAbsent,
			wantConfirm: "欠席を確定する",
		},
		{
			name:        "cancel dialog",
			msg:         ui.CancelConfirmDialog(s),
			wantContent: "2026-04-24(金) の募集をキャンセルしますか？",
			wantKind:    ui.CustomActionCancel,
			wantConfirm: "募集をキャンセルする",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.msg.Content != tc.wantContent || !reflect.DeepEqual(tc.msg.Mentions, discord.MentionNone()) {
				t.Fatalf("dialog = %+v, want content %q without mentions", tc.msg, tc.wantContent)
			}
			if len(tc.msg.Buttons) != 2 {
				t.Fatalf("buttons = %+v, want 2", tc.msg.Buttons)
			}
			confirm, abort := tc.msg.Buttons[0], tc.msg.Buttons[1]
			if confirm.Label != tc.wantConfirm || confirm.Style != discord.ButtonStyleDanger || confirm.Disabled {
				t.Errorf("confirm button = %+v", confirm)
			}
			if abort.Label != "取りやめる" || abort.Style != discord.ButtonStyleSecondary || abort.Disabled {
				t.Errorf("abort button = %+v", abort)
			}
			parsedConfirm, err := ui.ParseCustomID(confirm.CustomID)
			if err != nil || parsedConfirm.Kind != tc.wantKind || parsedConfirm.SessionLegacyID != s.LegacyID || parsedConfirm.Decision != ui.ConfirmDecisionConfirm {
				t.Errorf("confirm custom_id %q parsed as (%+v, %v)", confirm.CustomID, parsedConfirm, err)
			}
			parsedAbort, err := ui.ParseCustomID(abort.CustomID)
			if err != nil || parsedAbort.Kind != tc.wantKind || parsedAbort.SessionLegacyID != s.LegacyID || parsedAbort.Decision != ui.ConfirmDecisionAbort {
				t.Errorf("abort custom_id %q parsed as (%+v, %v)", abort.CustomID, parsedAbort, err)
			}
		})
	}

	checkPlain := func(name string, got discord.Message, want string) {
		t.Helper()
		if got.Content != want || !reflect.DeepEqual(got.Mentions, discord.MentionNone()) || len(got.Buttons) != 0 {
			t.Errorf("%s = %+v, want plain %q", name, got, want)
		}
	}
	checkPlain("aborted", ui.ConfirmationAborted(), "操作を取りやめました。")
	checkPlain("absent accepted", ui.AbsentOutcomeMessage(attendance.OutcomeAccepted), "欠席を確定しました。")
	checkPlain("absent expired", ui.AbsentOutcomeMessage(attendance.OutcomeRejectedExpired), "回答締切の 21:30 を過ぎています。")
	checkPlain("absent closed", ui.AbsentOutcomeMessage(attendance.OutcomeRejectedNotActive), "この募集の回答受付は終了しています。")
	checkPlain("cancel accepted", ui.CancelOutcomeMessage(attendance.OutcomeAccepted), "募集をキャンセルしました。")
	checkPlain("cancel not found", ui.CancelOutcomeMessage(attendance.OutcomeRejectedNotFound), "キャンセルできる進行中の募集がありません。")
	checkPlain("cancel not active", ui.CancelOutcomeMessage(attendance.OutcomeRejectedNotActive), "キャンセルできる進行中の募集がありません。")
	checkPlain("cancel expired", ui.CancelOutcomeMessage(attendance.OutcomeRejectedExpired), "この募集のキャンセル期限に達しました。")

	week, err := attendance.ParseWeekKey("2026-W17")
	if err != nil {
		t.Fatal(err)
	}
	const nonce = "33333333-4444-4555-8666-777777777777"
	weekly := ui.CancelWeekConfirmDialog(week, nonce)
	if weekly.Content != "2026-W17 の金曜自動募集を停止しますか？ 手動募集は引き続き利用できます。" ||
		!reflect.DeepEqual(weekly.Mentions, discord.MentionNone()) || len(weekly.Buttons) != 2 {
		t.Fatalf("weekly dialog = %+v", weekly)
	}
	if weekly.Buttons[0].Label != "金曜自動募集を停止する" || weekly.Buttons[0].Style != discord.ButtonStyleDanger || weekly.Buttons[0].Disabled ||
		weekly.Buttons[1].Label != "取りやめる" || weekly.Buttons[1].Style != discord.ButtonStyleSecondary || weekly.Buttons[1].Disabled {
		t.Fatalf("weekly buttons = %+v", weekly.Buttons)
	}
	for i, decision := range []ui.ConfirmDecision{ui.ConfirmDecisionConfirm, ui.ConfirmDecisionAbort} {
		parsed, err := ui.ParseCustomID(weekly.Buttons[i].CustomID)
		if err != nil || parsed.Kind != ui.CustomActionCancelWeek || parsed.WeekKey != week ||
			parsed.Nonce != nonce || parsed.Decision != decision || parsed.SessionLegacyID != "" {
			t.Errorf("weekly button %d custom_id %q parsed as (%+v, %v)", i, weekly.Buttons[i].CustomID, parsed, err)
		}
	}
	checkPlain("cancel_week accepted", ui.CancelWeekOutcomeMessage(attendance.OutcomeAccepted), "今週の金曜自動募集を停止しました。")
	checkPlain("cancel_week expired", ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedExpired), "確認後に週が変わりました。対象の週を確認してください。")
	checkPlain("cancel_week conflict", ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedConflict), "今週の金曜自動募集はすでに作成されています。")
	checkPlain("cancel_week already set", ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedAlreadySet), "今週の金曜自動募集はすでに停止されています。")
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
