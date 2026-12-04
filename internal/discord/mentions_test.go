package discord

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAllowedMentionsJSONSerializationAndRosterGuard(t *testing.T) {
	t.Parallel()

	allowlist := map[string]struct{}{
		"323456789012345678": {},
		"423456789012345678": {},
	}

	amNone, err := buildAllowedMentions(MentionNone(), allowlist)
	if err != nil {
		t.Fatalf("buildAllowedMentions(None): %v", err)
	}
	b, err := json.Marshal(amNone)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	got := string(b)
	if !strings.Contains(got, `"parse":[]`) {
		t.Errorf("expected explicit empty parse array in JSON, got %s", got)
	}
	if !strings.Contains(got, `"roles":[]`) || !strings.Contains(got, `"users":[]`) {
		t.Errorf("expected explicit empty roles/users arrays in JSON, got %s", got)
	}

	amUser, err := buildAllowedMentions(MentionUsers("323456789012345678"), allowlist)
	if err != nil {
		t.Fatalf("buildAllowedMentions(User): %v", err)
	}
	b, err = json.Marshal(amUser)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if !strings.Contains(string(b), `"parse":[]`) || !strings.Contains(string(b), `"323456789012345678"`) {
		t.Errorf("unexpected allowed_mentions JSON: %s", string(b))
	}

	if _, err := buildAllowedMentions(MentionUsers("999999999999999999"), allowlist); err == nil {
		t.Error("expected error for user outside roster allowlist")
	}
}
