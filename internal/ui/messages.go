package ui

import (
	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

// TryAgainLaterMessage returns the private message shown while starting or draining.
func TryAgainLaterMessage() discord.Message {
	return discord.Message{Content: "起動中または再起動中です。少し待ってからもう一度お試しください。"}
}

// UncertainOutcomeMessage returns the private message shown when a DB write
// times out or loses its response after starting.
func UncertainOutcomeMessage() discord.Message {
	return discord.Message{Content: "処理結果を確認できませんでした。最新の表示を確認してください。"}
}

// ReadFailedMessage returns the private message shown when a read-only
// command cannot load the current state.
func ReadFailedMessage() discord.Message {
	return discord.Message{Content: "状態を読み取れませんでした。少し待ってからもう一度お試しください。"}
}

// RejectReason classifies interactions refused without side effects.
type RejectReason string

const (
	RejectWrongGuild     RejectReason = "wrong_guild"
	RejectWrongChannel   RejectReason = "wrong_channel"
	RejectNotMember      RejectReason = "not_member"
	RejectInvalidButton  RejectReason = "invalid_button"
	RejectUnknownCommand RejectReason = "unknown_command"
	RejectUnavailable    RejectReason = "unavailable"
)

// RejectMessage returns the private refusal shown only to the caller.
func RejectMessage(reason RejectReason) discord.Message {
	switch reason {
	case RejectWrongGuild:
		return discord.Message{Content: "このサーバーでは使えません。"}
	case RejectWrongChannel:
		return discord.Message{Content: "出欠用のチャンネルで操作してください。"}
	case RejectNotMember:
		return discord.Message{Content: "この Bot は登録メンバーだけが使えます。"}
	case RejectInvalidButton:
		return discord.Message{Content: "このボタンは読み取れません。最新のメッセージから操作してください。"}
	case RejectUnknownCommand:
		return discord.Message{Content: "このコマンドには対応していません。"}
	case RejectUnavailable:
		return discord.Message{Content: "この操作は現在使えません。"}
	default:
		return discord.Message{Content: "この操作は受け付けられません。"}
	}
}

// BusyMessage is returned when a command could not start within its queue budget.
func BusyMessage() discord.Message {
	return discord.Message{Content: "処理が混み合っています。少し待ってからもう一度お試しください。"}
}

// CommandOutcomeMessage renders the private result of /ask or a refused button.
func CommandOutcomeMessage(kind attendance.OutcomeKind) discord.Message {
	switch kind {
	case attendance.OutcomeAccepted:
		return discord.Message{Content: "本日分の出欠確認を受け付けました。"}
	case attendance.OutcomeRejectedConflict:
		return discord.Message{Content: "本日分の募集がすでにあるか、進行中の募集があります。/status で確認してください。"}
	case attendance.OutcomeRejectedNotFound, attendance.OutcomeRejectedNotActive:
		return discord.Message{Content: "この募集の回答受付は終了しています。"}
	case attendance.OutcomeRejectedExpired:
		return discord.Message{Content: "回答締切の 21:30 を過ぎています。"}
	case attendance.OutcomeRejectedPendingMsg:
		return discord.Message{Content: "募集の投稿を確定しています。少し待ってからもう一度お試しください。"}
	case attendance.OutcomeRejectedStaleMsg:
		return discord.Message{Content: "古い募集メッセージです。最新の募集から回答してください。"}
	case attendance.OutcomeRejectedAlreadySet:
		return RejectMessage(RejectUnavailable)
	default:
		return discord.Message{Content: "この操作は受け付けられません。"}
	}
}
