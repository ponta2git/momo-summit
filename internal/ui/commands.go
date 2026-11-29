package ui

import "momo-summit/internal/discord"

// Command identifies one of the four fixed guild slash commands.
type Command string

const (
	CommandAsk        Command = "ask"
	CommandCancel     Command = "cancel"
	CommandCancelWeek Command = "cancel_week"
	CommandStatus     Command = "status"
)

// ParseCommand accepts only the names of the four fixed slash commands.
func ParseCommand(name string) (Command, bool) {
	switch c := Command(name); c {
	case CommandAsk, CommandCancel, CommandCancelWeek, CommandStatus:
		return c, true
	default:
		return "", false
	}
}

// SlashCommands returns the fixed 4 guild slash commands synced on startup.
func SlashCommands() []discord.CommandDef {
	return []discord.CommandDef{
		{
			Name:        string(CommandAsk),
			Description: "当日の出欠確認を手動で開始します",
		},
		{
			Name:        string(CommandCancel),
			Description: "進行中の出欠確認または開催予定をキャンセルします",
		},
		{
			Name:        string(CommandCancelWeek),
			Description: "今週の未作成の金曜自動募集を停止します",
		},
		{
			Name:        string(CommandStatus),
			Description: "現在の出欠確認と今週の金曜自動募集の状態を表示します",
		},
	}
}
