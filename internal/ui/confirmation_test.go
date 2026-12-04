package ui_test

import (
	"testing"

	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
	"momo-summit/internal/ui"
)

// TestConfirmDialogs pins each dialog's text and its two buttons, with the
// custom_id strings written out as docs/contracts.md defines them.
func TestConfirmDialogs(t *testing.T) {
	t.Parallel()
	const (
		legacyID = "22222222-3333-4444-8555-666666666666"
		nonce    = "33333333-4444-4555-8666-777777777777"
	)
	s := askingSession(t, "2026-04-24")
	s.LegacyID = legacyID
	buttons := func(confirmID, confirmLabel, abortID string) []discord.Button {
		return []discord.Button{
			{CustomID: confirmID, Label: confirmLabel, Style: discord.ButtonStyleDanger},
			{CustomID: abortID, Label: "取りやめる", Style: discord.ButtonStyleSecondary},
		}
	}

	tests := []struct {
		name string
		got  discord.Message
		want discord.Message
	}{
		{
			name: "absent",
			got:  ui.AbsentConfirmDialog(s),
			want: discord.Message{
				Content: "2026-04-24(金) の回を欠席しますか？ 確定すると、この回はお流れになります。",
				Buttons: buttons("ask_absent:"+legacyID+":confirm", "欠席を確定する", "ask_absent:"+legacyID+":abort"),
			},
		},
		{
			name: "cancel",
			got:  ui.CancelConfirmDialog(s),
			want: discord.Message{
				Content: "2026-04-24(金) の募集をキャンセルしますか？",
				Buttons: buttons("cancel:"+legacyID+":confirm", "募集をキャンセルする", "cancel:"+legacyID+":abort"),
			},
		},
		{
			name: "cancel_week",
			got:  ui.CancelWeekConfirmDialog(mustWeekKey(t, "2026-W17"), nonce),
			want: discord.Message{
				Content: "2026-W17 の金曜自動募集を停止しますか？ 手動募集は引き続き利用できます。",
				Buttons: buttons("cancel_week:2026-W17:"+nonce+":confirm", "金曜自動募集を停止する", "cancel_week:2026-W17:"+nonce+":abort"),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertMessage(t, tc.got, tc.want)
		})
	}
}

// TestConfirmationOutcomeMessages pins the private reply after each dialog
// button. Every reply is plain text that pings nobody.
func TestConfirmationOutcomeMessages(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		got  discord.Message
		want string
	}{
		{"aborted", ui.ConfirmationAborted(), "操作を取りやめました。"},
		{"absent accepted", ui.AbsentOutcomeMessage(attendance.OutcomeAccepted), "欠席を確定しました。"},
		{"absent expired", ui.AbsentOutcomeMessage(attendance.OutcomeRejectedExpired), "回答締切の 21:30 を過ぎています。"},
		{"absent closed", ui.AbsentOutcomeMessage(attendance.OutcomeRejectedNotActive), "この募集の回答受付は終了しています。"},
		{"cancel accepted", ui.CancelOutcomeMessage(attendance.OutcomeAccepted), "募集をキャンセルしました。"},
		{"cancel not found", ui.CancelOutcomeMessage(attendance.OutcomeRejectedNotFound), "キャンセルできる進行中の募集がありません。"},
		{"cancel not active", ui.CancelOutcomeMessage(attendance.OutcomeRejectedNotActive), "キャンセルできる進行中の募集がありません。"},
		{"cancel expired", ui.CancelOutcomeMessage(attendance.OutcomeRejectedExpired), "この募集のキャンセル期限に達しました。"},
		{"cancel_week accepted", ui.CancelWeekOutcomeMessage(attendance.OutcomeAccepted), "今週の金曜自動募集を停止しました。"},
		{"cancel_week expired", ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedExpired), "確認後に週が変わりました。対象の週を確認してください。"},
		{"cancel_week conflict", ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedConflict), "今週の金曜自動募集はすでに作成されています。"},
		{"cancel_week already set", ui.CancelWeekOutcomeMessage(attendance.OutcomeRejectedAlreadySet), "今週の金曜自動募集はすでに停止されています。"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertMessage(t, tc.got, discord.Message{Content: tc.want})
		})
	}
}
