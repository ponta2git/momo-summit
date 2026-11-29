package discord

import (
	"errors"

	disgodiscord "github.com/disgoorg/disgo/discord"
)

// maxButtonsPerRow is Discord's limit of buttons in one action row.
const maxButtonsPerRow = 5

// buildComponents lays out buttons in a single action row. No buttons yields
// an empty, non-nil slice so that an edit removes existing buttons.
func buildComponents(buttons []Button) ([]disgodiscord.LayoutComponent, error) {
	if len(buttons) == 0 {
		return []disgodiscord.LayoutComponent{}, nil
	}
	if len(buttons) > maxButtonsPerRow {
		return nil, errors.New("too many buttons for one action row")
	}
	row := make([]disgodiscord.InteractiveComponent, 0, len(buttons))
	for _, b := range buttons {
		style, ok := buttonStyle(b.Style)
		if !ok || b.CustomID == "" || b.Label == "" {
			return nil, errors.New("invalid button")
		}
		row = append(row, disgodiscord.ButtonComponent{
			Style:    style,
			Label:    b.Label,
			CustomID: b.CustomID,
			Disabled: b.Disabled,
		})
	}
	return []disgodiscord.LayoutComponent{disgodiscord.ActionRowComponent{Components: row}}, nil
}

func buttonStyle(s ButtonStyle) (disgodiscord.ButtonStyle, bool) {
	switch s {
	case ButtonStylePrimary:
		return disgodiscord.ButtonStylePrimary, true
	case ButtonStyleSecondary:
		return disgodiscord.ButtonStyleSecondary, true
	case ButtonStyleDanger:
		return disgodiscord.ButtonStyleDanger, true
	default:
		return 0, false
	}
}
