package ui

import (
	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

// ConfirmationDialog is shown only to the caller. Both buttons pin the displayed session.
func ConfirmationDialog(action CustomActionKind, s attendance.Session) discord.Message {
	date := formatDate(s.CandidateDate)
	content := date + " の募集をキャンセルしますか？"
	label := "募集をキャンセルする"
	customID := FormatCancelCustomID
	if action == CustomActionAskAbsent {
		content = date + " の回を欠席しますか？ 確定すると、この回はお流れになります。"
		label = "欠席を確定する"
		customID = FormatAskAbsentCustomID
	}
	return discord.Message{Content: content, Buttons: []discord.Button{
		{CustomID: customID(s.LegacyID, ConfirmDecisionConfirm), Label: label, Style: discord.ButtonStyleDanger},
		{CustomID: customID(s.LegacyID, ConfirmDecisionAbort), Label: "取りやめる", Style: discord.ButtonStyleSecondary},
	}}
}

// ConfirmationOutcome renders both preview refusals and the final private reply.
func ConfirmationOutcome(action CustomActionKind, kind attendance.OutcomeKind) discord.Message {
	if kind == attendance.OutcomeAccepted {
		if action == CustomActionCancel {
			return discord.Message{Content: "募集をキャンセルしました。"}
		}
		return discord.Message{Content: "欠席を確定しました。"}
	}
	if action == CustomActionCancel {
		if kind == attendance.OutcomeRejectedNotFound || kind == attendance.OutcomeRejectedNotActive {
			return discord.Message{Content: "キャンセルできる進行中の募集がありません。"}
		}
		if kind == attendance.OutcomeRejectedExpired {
			return discord.Message{Content: "この募集のキャンセル期限に達しました。"}
		}
	}
	return CommandOutcomeMessage(kind)
}

func ConfirmationAborted() discord.Message {
	return discord.Message{Content: "操作を取りやめました。"}
}
