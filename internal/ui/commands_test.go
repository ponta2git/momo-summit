package ui_test

import (
	"testing"

	"momo-summit/internal/ui"
)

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

func TestSlashCommandsFixedSet(t *testing.T) {
	t.Parallel()

	cmds := ui.SlashCommands()
	if len(cmds) != 4 {
		t.Fatalf("len(SlashCommands) = %d, want 4", len(cmds))
	}
}
