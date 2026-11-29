package ui_test

import (
	"testing"

	"momo-summit/internal/attendance"
	"momo-summit/internal/ui"
)

const (
	sessionID = "11111111-2222-4333-8444-555555555555"
	weekNonce = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
)

type customIDCase struct {
	wire string
	want ui.CustomID
}

func customIDContract(tb testing.TB) []customIDCase {
	tb.Helper()
	week, err := attendance.ParseWeekKey("2026-W17")
	if err != nil {
		tb.Fatal(err)
	}
	return []customIDCase{
		{"ask:" + sessionID + ":t2200", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: sessionID, Choice: attendance.ChoiceT2200}},
		{"ask:" + sessionID + ":t2230", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: sessionID, Choice: attendance.ChoiceT2230}},
		{"ask:" + sessionID + ":t2300", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: sessionID, Choice: attendance.ChoiceT2300}},
		{"ask:" + sessionID + ":t2330", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: sessionID, Choice: attendance.ChoiceT2330}},
		{"ask:" + sessionID + ":absent", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: sessionID, Choice: attendance.ChoiceAbsent}},
		{"ask_absent:" + sessionID + ":confirm", ui.CustomID{Kind: ui.CustomActionAskAbsent, SessionLegacyID: sessionID, Decision: ui.ConfirmDecisionConfirm}},
		{"ask_absent:" + sessionID + ":abort", ui.CustomID{Kind: ui.CustomActionAskAbsent, SessionLegacyID: sessionID, Decision: ui.ConfirmDecisionAbort}},
		{"cancel:" + sessionID + ":confirm", ui.CustomID{Kind: ui.CustomActionCancel, SessionLegacyID: sessionID, Decision: ui.ConfirmDecisionConfirm}},
		{"cancel:" + sessionID + ":abort", ui.CustomID{Kind: ui.CustomActionCancel, SessionLegacyID: sessionID, Decision: ui.ConfirmDecisionAbort}},
		{"cancel_week:2026-W17:" + weekNonce + ":confirm", ui.CustomID{Kind: ui.CustomActionCancelWeek, WeekKey: week, Nonce: weekNonce, Decision: ui.ConfirmDecisionConfirm}},
		{"cancel_week:2026-W17:" + weekNonce + ":abort", ui.CustomID{Kind: ui.CustomActionCancelWeek, WeekKey: week, Nonce: weekNonce, Decision: ui.ConfirmDecisionAbort}},
	}
}

var rejectedCustomIDs = []string{
	"",
	"unknown:" + sessionID + ":confirm",
	"ask:not-a-uuid:t2200",
	"ask:" + sessionID + ":t2100",
	"ask:" + sessionID + ":T2200",
	"ask:" + sessionID + ":t2200:",
	"ask:11111111222243338444555555555555:t2200",
	"ask:11111111-2222-4333-8444-55555555555A:t2200",
	"ask_absent:" + sessionID + ":yes",
	"cancel:" + sessionID + ":confirm:extra",
	"cancel_week:2026-W17:confirm",
	"cancel_week:2025-W53:" + weekNonce + ":confirm",
	"cancel_week:2026-W17:not-uuid:confirm",
}

// Check the unused fields too: a formatter only sees the fields for its own kind.
func formatCustomID(t *testing.T, id ui.CustomID) string {
	t.Helper()
	used := ui.CustomID{Kind: id.Kind}
	var wire string
	switch id.Kind {
	case ui.CustomActionAsk:
		used.SessionLegacyID, used.Choice = id.SessionLegacyID, id.Choice
		wire = ui.FormatAskCustomID(id.SessionLegacyID, id.Choice)
	case ui.CustomActionAskAbsent:
		used.SessionLegacyID, used.Decision = id.SessionLegacyID, id.Decision
		wire = ui.FormatAskAbsentCustomID(id.SessionLegacyID, id.Decision)
	case ui.CustomActionCancel:
		used.SessionLegacyID, used.Decision = id.SessionLegacyID, id.Decision
		wire = ui.FormatCancelCustomID(id.SessionLegacyID, id.Decision)
	case ui.CustomActionCancelWeek:
		used.WeekKey, used.Nonce, used.Decision = id.WeekKey, id.Nonce, id.Decision
		wire = ui.FormatCancelWeekCustomID(id.WeekKey, id.Nonce, id.Decision)
	default:
		t.Fatalf("unexpected custom_id kind %q", id.Kind)
	}
	if used != id {
		t.Fatalf("custom_id %q: got %+v, want %+v", wire, id, used)
	}
	return wire
}

func TestCustomIDRoundTripAndValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range customIDContract(t) {
		t.Run(tc.wire, func(t *testing.T) {
			t.Parallel()
			if got, err := ui.ParseCustomID(tc.wire); err != nil || got != tc.want {
				t.Fatalf("ParseCustomID(%q) = %+v, %v; want %+v", tc.wire, got, err, tc.want)
			}
			if wire := formatCustomID(t, tc.want); wire != tc.wire {
				t.Fatalf("format(%+v) = %q, want %q", tc.want, wire, tc.wire)
			}
		})
	}
	for _, wire := range rejectedCustomIDs {
		if got, err := ui.ParseCustomID(wire); err == nil {
			t.Errorf("ParseCustomID(%q) accepted %+v, want rejection", wire, got)
		}
	}
}

func FuzzParseCustomID(f *testing.F) {
	for _, tc := range customIDContract(f) {
		f.Add(tc.wire)
	}
	for _, wire := range rejectedCustomIDs {
		f.Add(wire)
	}

	f.Fuzz(func(t *testing.T, wire string) {
		id, err := ui.ParseCustomID(wire)
		if err != nil {
			return
		}
		formatted := formatCustomID(t, id)
		if formatted != wire {
			t.Fatalf("round trip for %q via %+v = %q", wire, id, formatted)
		}
		if got, err := ui.ParseCustomID(formatted); err != nil || got != id {
			t.Fatalf("reparse %q = %+v, %v; want %+v", formatted, got, err, id)
		}
		for _, invalid := range [...]string{wire + ":extra", " " + wire, wire + " "} {
			if got, err := ui.ParseCustomID(invalid); err == nil {
				t.Fatalf("ParseCustomID(%q) accepted %+v, want rejection", invalid, got)
			}
		}
	})
}

func TestSlashCommandsFixedSet(t *testing.T) {
	t.Parallel()

	cmds := ui.SlashCommands()
	if len(cmds) != 4 {
		t.Fatalf("len(SlashCommands) = %d, want 4", len(cmds))
	}
}
