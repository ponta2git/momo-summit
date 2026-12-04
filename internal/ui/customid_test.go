package ui_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"momo-summit/internal/attendance"
	"momo-summit/internal/ui"
)

type customIDCase struct {
	wire string
	want ui.CustomID
}

func customIDContract(tb testing.TB) []customIDCase {
	tb.Helper()
	week := mustWeekKey(tb, "2026-W17")
	return []customIDCase{
		{"ask:" + testSessionID + ":t2200", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: testSessionID, Choice: attendance.ChoiceT2200}},
		{"ask:" + testSessionID + ":t2230", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: testSessionID, Choice: attendance.ChoiceT2230}},
		{"ask:" + testSessionID + ":t2300", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: testSessionID, Choice: attendance.ChoiceT2300}},
		{"ask:" + testSessionID + ":t2330", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: testSessionID, Choice: attendance.ChoiceT2330}},
		{"ask:" + testSessionID + ":absent", ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: testSessionID, Choice: attendance.ChoiceAbsent}},
		{"ask_absent:" + testSessionID + ":confirm", ui.CustomID{Kind: ui.CustomActionAskAbsent, SessionLegacyID: testSessionID, Decision: ui.ConfirmDecisionConfirm}},
		{"ask_absent:" + testSessionID + ":abort", ui.CustomID{Kind: ui.CustomActionAskAbsent, SessionLegacyID: testSessionID, Decision: ui.ConfirmDecisionAbort}},
		{"cancel:" + testSessionID + ":confirm", ui.CustomID{Kind: ui.CustomActionCancel, SessionLegacyID: testSessionID, Decision: ui.ConfirmDecisionConfirm}},
		{"cancel:" + testSessionID + ":abort", ui.CustomID{Kind: ui.CustomActionCancel, SessionLegacyID: testSessionID, Decision: ui.ConfirmDecisionAbort}},
		{"cancel_week:2026-W17:" + weekNonce + ":confirm", ui.CustomID{Kind: ui.CustomActionCancelWeek, WeekKey: week, Nonce: weekNonce, Decision: ui.ConfirmDecisionConfirm}},
		{"cancel_week:2026-W17:" + weekNonce + ":abort", ui.CustomID{Kind: ui.CustomActionCancelWeek, WeekKey: week, Nonce: weekNonce, Decision: ui.ConfirmDecisionAbort}},
	}
}

var rejectedCustomIDs = []string{
	"",
	"unknown:" + testSessionID + ":confirm",
	"ask:not-a-uuid:t2200",
	"ask:" + testSessionID + ":t2100",
	"ask:" + testSessionID + ":T2200",
	"ask:" + testSessionID + ":t2200:",
	"ask:11111111222243338444555555555555:t2200",
	"ask:11111111-2222-4333-8444-55555555555A:t2200",
	"ask_absent:" + testSessionID + ":yes",
	"cancel:" + testSessionID + ":confirm:extra",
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

// TestCustomIDRoundTripsOverGeneratedValues checks, over seeded random
// canonical UUIDs and week keys from 2000 to 2099, that every formatter
// writes the docs/contracts.md layout assembled here independently, that
// parsing it restores every field, and that the same ID with its UUID in
// upper case is rejected as non-canonical.
func TestCustomIDRoundTripsOverGeneratedValues(t *testing.T) {
	t.Parallel()

	choiceTokens := map[attendance.Choice]string{
		attendance.ChoiceT2200: "t2200", attendance.ChoiceT2230: "t2230", attendance.ChoiceT2300: "t2300",
		attendance.ChoiceT2330: "t2330", attendance.ChoiceAbsent: "absent",
	}
	decisions := []ui.ConfirmDecision{ui.ConfirmDecisionConfirm, ui.ConfirmDecisionAbort}
	from := time.Date(2000, time.January, 1, 0, 0, 0, 0, attendance.JST).Unix()
	to := time.Date(2100, time.January, 1, 0, 0, 0, 0, attendance.JST).Unix()

	// generatedID is one formatted custom_id, the layout it must have, the
	// fields it must parse to and the UUID whose spelling must be canonical.
	type generatedID struct {
		wire, want string
		id         ui.CustomID
		uuid       string
	}
	rng := rand.New(rand.NewPCG(0x637573, 0x746f6d))
	for range 500 {
		id, nonce := randomUUID(rng), randomUUID(rng)
		week := attendance.WeekKeyFromTime(time.Unix(from+rng.Int64N(to-from), 0))
		decision := decisions[rng.IntN(len(decisions))]
		cases := []generatedID{
			{
				wire: ui.FormatAskAbsentCustomID(id, decision), want: "ask_absent:" + id + ":" + string(decision), uuid: id,
				id: ui.CustomID{Kind: ui.CustomActionAskAbsent, SessionLegacyID: id, Decision: decision},
			},
			{
				wire: ui.FormatCancelCustomID(id, decision), want: "cancel:" + id + ":" + string(decision), uuid: id,
				id: ui.CustomID{Kind: ui.CustomActionCancel, SessionLegacyID: id, Decision: decision},
			},
			{
				wire: ui.FormatCancelWeekCustomID(week, nonce, decision), want: "cancel_week:" + week.String() + ":" + nonce + ":" + string(decision), uuid: nonce,
				id: ui.CustomID{Kind: ui.CustomActionCancelWeek, WeekKey: week, Nonce: nonce, Decision: decision},
			},
		}
		for choice, token := range choiceTokens {
			cases = append(cases, generatedID{
				wire: ui.FormatAskCustomID(id, choice), want: "ask:" + id + ":" + token, uuid: id,
				id: ui.CustomID{Kind: ui.CustomActionAsk, SessionLegacyID: id, Choice: choice},
			})
		}

		for _, c := range cases {
			if c.wire != c.want {
				t.Fatalf("formatted %+v as %q, want %q", c.id, c.wire, c.want)
			}
			if got, err := ui.ParseCustomID(c.wire); err != nil || got != c.id {
				t.Fatalf("ParseCustomID(%q) = %+v, %v; want %+v", c.wire, got, err, c.id)
			}
			if upper := strings.Replace(c.wire, c.uuid, strings.ToUpper(c.uuid), 1); upper != c.wire {
				if got, err := ui.ParseCustomID(upper); err == nil {
					t.Fatalf("ParseCustomID(%q) accepted a non-canonical UUID as %+v", upper, got)
				}
			}
		}
	}
}

// randomUUID returns a random canonical (lowercase, hyphenated) version 4 UUID.
func randomUUID(rng *rand.Rand) string {
	return fmt.Sprintf("%08x-%04x-4%03x-%x%03x-%012x",
		rng.Uint32(), rng.Uint32N(1<<16), rng.Uint32N(1<<12), 8+rng.Uint32N(4), rng.Uint32N(1<<12), rng.Uint64N(1<<48))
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
