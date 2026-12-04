package ui

import (
	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

// AbsentConfirmDialog builds the private confirmation dialog for a public absence button.
func AbsentConfirmDialog(s attendance.Session) discord.Message {
	return confirmDialog(
		formatDate(s.CandidateDate)+" の回を欠席しますか？ 確定すると、この回はお流れになります。",
		FormatAskAbsentCustomID(s.LegacyID, ConfirmDecisionConfirm),
		"欠席を確定する",
		FormatAskAbsentCustomID(s.LegacyID, ConfirmDecisionAbort),
	)
}

// CancelConfirmDialog builds the private confirmation dialog for /cancel.
func CancelConfirmDialog(s attendance.Session) discord.Message {
	return confirmDialog(
		formatDate(s.CandidateDate)+" の募集をキャンセルしますか？",
		FormatCancelCustomID(s.LegacyID, ConfirmDecisionConfirm),
		"募集をキャンセルする",
		FormatCancelCustomID(s.LegacyID, ConfirmDecisionAbort),
	)
}

// CancelWeekConfirmDialog pins both buttons to the ISO week shown to the caller.
func CancelWeekConfirmDialog(week attendance.WeekKey, nonce string) discord.Message {
	return confirmDialog(
		week.String()+" の金曜自動募集を停止しますか？ 手動募集は引き続き利用できます。",
		FormatCancelWeekCustomID(week, nonce, ConfirmDecisionConfirm),
		"金曜自動募集を停止する",
		FormatCancelWeekCustomID(week, nonce, ConfirmDecisionAbort),
	)
}

func confirmDialog(content, confirmID, confirmLabel, abortID string) discord.Message {
	return discord.Message{
		Content: content,
		Buttons: []discord.Button{
			{CustomID: confirmID, Label: confirmLabel, Style: discord.ButtonStyleDanger},
			{CustomID: abortID, Label: "取りやめる", Style: discord.ButtonStyleSecondary},
		},
	}
}

// AbsentOutcomeMessage renders the private result of absence preview and confirmation.
func AbsentOutcomeMessage(kind attendance.OutcomeKind) discord.Message {
	if kind == attendance.OutcomeAccepted {
		return discord.Message{Content: "欠席を確定しました。"}
	}
	return CommandOutcomeMessage(kind)
}

// CancelOutcomeMessage renders the private result of /cancel preview and confirmation.
func CancelOutcomeMessage(kind attendance.OutcomeKind) discord.Message {
	switch kind {
	case attendance.OutcomeAccepted:
		return discord.Message{Content: "募集をキャンセルしました。"}
	case attendance.OutcomeRejectedNotFound, attendance.OutcomeRejectedNotActive:
		return discord.Message{Content: "キャンセルできる進行中の募集がありません。"}
	case attendance.OutcomeRejectedExpired:
		return discord.Message{Content: "この募集のキャンセル期限に達しました。"}
	case attendance.OutcomeRejectedPendingMsg, attendance.OutcomeRejectedStaleMsg,
		attendance.OutcomeRejectedConflict, attendance.OutcomeRejectedAlreadySet:
		return CommandOutcomeMessage(kind)
	default:
		return CommandOutcomeMessage(kind)
	}
}

// CancelWeekOutcomeMessage renders the private result of /cancel_week preview and confirmation.
func CancelWeekOutcomeMessage(kind attendance.OutcomeKind) discord.Message {
	switch kind {
	case attendance.OutcomeAccepted:
		return discord.Message{Content: "今週の金曜自動募集を停止しました。"}
	case attendance.OutcomeRejectedExpired:
		return discord.Message{Content: "確認後に週が変わりました。対象の週を確認してください。"}
	case attendance.OutcomeRejectedConflict:
		return discord.Message{Content: "今週の金曜自動募集はすでに作成されています。"}
	case attendance.OutcomeRejectedAlreadySet:
		return discord.Message{Content: "今週の金曜自動募集はすでに停止されています。"}
	case attendance.OutcomeRejectedNotFound, attendance.OutcomeRejectedNotActive,
		attendance.OutcomeRejectedStaleMsg, attendance.OutcomeRejectedPendingMsg:
		return CommandOutcomeMessage(kind)
	default:
		return CommandOutcomeMessage(kind)
	}
}

// ConfirmationAborted renders the private reply when a confirmation dialog is dismissed.
func ConfirmationAborted() discord.Message {
	return discord.Message{Content: "操作を取りやめました。"}
}
