package ui_test

import (
	"slices"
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

// TestSlashCommandsFixedSet pins the synced commands to the four that
// docs/requirements.md lists, each with a description for Discord to show.
func TestSlashCommandsFixedSet(t *testing.T) {
	t.Parallel()

	var names []string
	for _, def := range ui.SlashCommands() {
		names = append(names, def.Name)
		if def.Description == "" {
			t.Errorf("/%s has no description", def.Name)
		}
	}
	if want := []string{"ask", "cancel", "cancel_week", "status"}; !slices.Equal(names, want) {
		t.Fatalf("SlashCommands names = %q, want %q", names, want)
	}
}
