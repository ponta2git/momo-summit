package discord

import (
	"testing"
)

func TestBuildComponentsRejectsInvalidButtons(t *testing.T) {
	t.Parallel()
	valid := Button{CustomID: "x", Label: "x", Style: ButtonStylePrimary}
	for name, buttons := range map[string][]Button{
		"six buttons":   {valid, valid, valid, valid, valid, valid},
		"unknown style": {{CustomID: "x", Label: "x"}},
		"no custom id":  {{Label: "x", Style: ButtonStylePrimary}},
		"no label":      {{CustomID: "x", Style: ButtonStylePrimary}},
	} {
		if _, err := buildComponents(buttons); err == nil {
			t.Errorf("%s: buildComponents accepted invalid buttons", name)
		}
	}
}
