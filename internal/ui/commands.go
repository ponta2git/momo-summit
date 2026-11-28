package ui

import "momo-summit/internal/discord"

// SlashCommands returns the fixed 4 guild slash commands synced on startup.
func SlashCommands() []discord.CommandDef {
	return []discord.CommandDef{
		{
			Name:        "ask",
			Description: "当日の出欠確認を手動で開始します",
		},
		{
			Name:        "cancel",
			Description: "進行中の出欠確認または開催予定をキャンセルします",
		},
		{
			Name:        "cancel_week",
			Description: "今週の未作成の金曜自動募集を停止します",
		},
		{
			Name:        "status",
			Description: "現在の出欠確認と今週の金曜自動募集の状態を表示します",
		},
	}
}
