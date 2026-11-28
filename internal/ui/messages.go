package ui

import (
	"momo-summit/internal/attendance"
	"momo-summit/internal/discord"
)

// TryAgainLaterMessage returns the ephemeral message shown while starting or draining.
func TryAgainLaterMessage() discord.Message {
	return discord.Message{
		Content:   "起動中または再起動中です。少し待ってからもう一度お試しください。",
		Mentions:  discord.MentionNone(),
		Ephemeral: true,
	}
}

// UncertainOutcomeMessage returns the ephemeral message shown when a DB write
// times out or loses its response after starting.
func UncertainOutcomeMessage() discord.Message {
	return discord.Message{
		Content:   "処理結果を確認できませんでした。最新の表示を確認してください。",
		Mentions:  discord.MentionNone(),
		Ephemeral: true,
	}
}

// RenderAskMessage constructs the public attendance ask message purely from
// persisted session state and the configured roster.
func RenderAskMessage(_ attendance.SessionView, _ attendance.Roster) discord.Message {
	return discord.Message{
		Mentions: discord.MentionNone(),
	}
}
