package ui_test

import (
	"reflect"
	"testing"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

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

	week := mustWeekKey(t, "2026-W17")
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
