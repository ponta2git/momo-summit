package attendance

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

// StartSlot returns the start slot once every roster member has answered with
// a time slot: each slot means "from this time on", so the latest chosen slot
// is the earliest time all members can join. ok is false while any member is
// unanswered or absent.
func StartSlot(roster Roster, responses []Response) (Slot, bool) {
	choices := make(map[MemberID]Choice, len(responses))
	for _, r := range responses {
		choices[r.MemberID] = r.Choice
	}

	var latest Slot
	for _, m := range roster.Members {
		slot, ok := choices[m.UserID].Slot()
		if !ok {
			return "", false
		}
		if latest == "" || slot.minuteOfDay() > latest.minuteOfDay() {
			latest = slot
		}
	}
	return latest, latest != ""
}

func (s Slot) minuteOfDay() int {
	hour, minute := s.Clock()
	return hour*60 + minute
}
