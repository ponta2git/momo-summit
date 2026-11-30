package attendance

import "time"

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
	for _, response := range responses {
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

// CheckAnswer checks a public answer button against the locked session.
func (s Session) CheckAnswer(now time.Time, messageID string) OutcomeKind {
	switch {
	case s.Status != StatusAsking:
		return OutcomeRejectedNotActive
	case !now.Before(s.DeadlineAt):
		return OutcomeRejectedExpired
	case s.AskMessageID == "":
		return OutcomeRejectedPendingMsg
	case s.AskMessageID != messageID:
		return OutcomeRejectedStaleMsg
	default:
		return OutcomeAccepted
	}
}

// SettleDue applies the deadline or reminder to the locked session's answers.
// The returned status changes only when a timer is due. A completed event
// can have no notification when recovery takes place at or after its start.
func (v SessionView) SettleDue(now time.Time, roster Roster) (Session, NoticeKind) {
	s := v.Session
	if s.Status == StatusAsking && !now.Before(s.DeadlineAt) {
		slot, ok := StartSlot(roster, v.Responses)
		if !ok {
			s.Status, s.CancelReason = StatusCompleted, CancelReasonDeadlineUnanswered
			if s.Source == SourcePostponed {
				s.CancelReason = CancelReasonSaturdayCancelled
			}
			return s, NoticeKindCancelled
		}
		s.DecidedStartAt = new(StartTimeOf(s.CandidateDate, slot))
		s.ReminderAt = new(ReminderOf(s.CandidateDate, slot))
		s.Status = StatusDecided
		if s.ReminderAt.Sub(now) < ReminderOmitThreshold {
			s.Status, s.ReminderSentAt = StatusCompleted, &now
		}
		return s, NoticeKindDecided
	}
	if s.Status == StatusDecided && s.ReminderAt != nil && !now.Before(*s.ReminderAt) && s.DecidedStartAt != nil {
		s.Status, s.ReminderSentAt = StatusCompleted, &now
		if now.Before(*s.DecidedStartAt) {
			return s, NoticeKindReminder
		}
	}
	return s, ""
}
