package ui

import "momo-summit/internal/discord"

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
