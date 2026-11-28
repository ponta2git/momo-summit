package ui_test

import (
	"testing"

	"momo-summit/internal/attendance"
	"momo-summit/internal/ui"
)

func TestCustomIDRoundTripAndValidation(t *testing.T) {
	t.Parallel()

	const (
		validSession = "11111111-2222-4333-8444-555555555555"
		validNonce   = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	)

	week, err := attendance.ParseWeekKey("2026-W17")
	if err != nil {
		t.Fatal(err)
	}

	validCases := []string{
		ui.FormatAskCustomID(validSession, attendance.ChoiceT2200),
		ui.FormatAskCustomID(validSession, attendance.ChoiceAbsent),
		ui.FormatAskAbsentCustomID(validSession, ui.ConfirmDecisionConfirm),
		ui.FormatCancelCustomID(validSession, ui.ConfirmDecisionAbort),
		ui.FormatCancelWeekCustomID(week, validNonce, ui.ConfirmDecisionConfirm),
	}
	for _, raw := range validCases {
		if _, err := ui.ParseCustomID(raw); err != nil {
			t.Errorf("ParseCustomID(%q) unexpected error: %v", raw, err)
		}
	}

	invalidCases := []string{
		"",
		"ask:not-a-uuid:t2200",
		"ask:" + validSession + ":t2100",
		"ask:11111111222243338444555555555555:t2200", // non-canonical UUID without hyphens
		"ask_absent:" + validSession + ":yes",
		"cancel:" + validSession + ":confirm:extra",
		"cancel_week:2025-W53:" + validNonce + ":confirm",
		"cancel_week:2026-W17:not-uuid:confirm",
	}
	for _, raw := range invalidCases {
		if _, err := ui.ParseCustomID(raw); err == nil {
			t.Errorf("ParseCustomID(%q) expected error, got nil", raw)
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
