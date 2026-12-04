package discord

import (
	"encoding/json"
	"slices"
	"testing"
)

// TestAllowedMentionsJSON pins the wire form Discord receives: parsing of
// message text is always off, and only listed users may be pinged.
func TestAllowedMentionsJSON(t *testing.T) {
	t.Parallel()
	allowlist := map[string]struct{}{testMemberID: {}, testOtherMemberID: {}}
	tests := []struct {
		name     string
		mentions Mentions
		want     string
	}{
		{"nobody", MentionNone(), `{"parse":[],"roles":[],"users":[],"replied_user":false}`},
		{"one member", MentionUsers(testMemberID), `{"parse":[],"roles":[],"users":["` + testMemberID + `"],"replied_user":false}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			am, err := buildAllowedMentions(tc.mentions, allowlist)
			if err != nil {
				t.Fatalf("buildAllowedMentions: %v", err)
			}
			got, err := json.Marshal(am)
			if err != nil {
				t.Fatalf("json.Marshal: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("allowed_mentions = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestBuildAllowedMentionsAllowsOnlyRoster proves, over every sequence of
// up to four targets drawn from two roster members and one outsider, that a
// single outsider refuses the whole message and that otherwise each roster
// member is allowed once, in first-mention order, with no roles and no
// parsing of the message text.
func TestBuildAllowedMentionsAllowsOnlyRoster(t *testing.T) {
	t.Parallel()
	const outsider = "999999999999999999"
	allowlist := map[string]struct{}{testMemberID: {}, testOtherMemberID: {}}
	pool := []string{testMemberID, testOtherMemberID, outsider}

	var sequences [][]string
	var extend func(seq []string)
	extend = func(seq []string) {
		sequences = append(sequences, seq)
		if len(seq) == 4 {
			return
		}
		for _, id := range pool {
			extend(append(slices.Clip(seq), id))
		}
	}
	extend(nil)

	for _, targets := range sequences {
		am, err := buildAllowedMentions(MentionUsers(targets...), allowlist)
		if slices.Contains(targets, outsider) {
			if err == nil {
				t.Fatalf("targets %q: outsider accepted as %+v", targets, am)
			}
			continue
		}
		var want []string
		for _, id := range targets {
			if !slices.Contains(want, id) {
				want = append(want, id)
			}
		}
		var got []string
		for _, id := range am.Users {
			got = append(got, id.String())
		}
		if err != nil || !slices.Equal(got, want) || am.Parse == nil || len(am.Parse) != 0 || am.Roles == nil || len(am.Roles) != 0 || am.Users == nil || am.RepliedUser {
			t.Fatalf("targets %q: got (%+v, %v), want users %q with empty parse and roles", targets, am, err, want)
		}
	}
	if len(sequences) != 1+3+9+27+81 {
		t.Fatalf("enumerated %d sequences, want 121", len(sequences))
	}
}
