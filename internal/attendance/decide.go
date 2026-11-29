package attendance

import "slices"

// Slot returns the start slot that a time choice stands for. ok is false for
// ChoiceAbsent and for any value outside the five buttons.
func (c Choice) Slot() (Slot, bool) {
	switch c {
	case ChoiceT2200:
		return Slot2200, true
	case ChoiceT2230:
		return Slot2230, true
	case ChoiceT2300:
		return Slot2300, true
	case ChoiceT2330:
		return Slot2330, true
	case ChoiceAbsent:
		return "", false
	default:
		return "", false
	}
}

// MemberChoice returns the member's answer, or the zero choice when unanswered.
// A session has one persisted response per member of the fixed four-person roster.
func MemberChoice(responses []Response, member MemberID) Choice {
	for _, response := range slices.Backward(responses) {
		if response.MemberID == member {
			return response.Choice
		}
	}
	return ""
}

// StartSlot returns the latest chosen time once every roster member has
// answered with a time slot. An absent or unanswered member has no slot.
func StartSlot(roster Roster, responses []Response) (Slot, bool) {
	var latest Slot
	for _, m := range roster.Members {
		slot, ok := MemberChoice(responses, m.UserID).Slot()
		if !ok {
			return "", false
		}
		// Valid slots use zero-padded 24-hour HH:MM and sort chronologically.
		latest = max(latest, slot)
	}
	return latest, latest != ""
}
