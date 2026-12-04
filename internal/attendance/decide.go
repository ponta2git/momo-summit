package attendance

import (
	"slices"
	"time"
)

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

// CheckAsking checks the shared cutoff for answers and confirmed absences.
func (s Session) CheckAsking(now time.Time) OutcomeKind {
	if s.Status != StatusAsking {
		return OutcomeRejectedNotActive
	}
	if !now.Before(s.DeadlineAt) {
		return OutcomeRejectedExpired
	}
	return OutcomeAccepted
}

// CheckCancel checks the cutoff for the session's current phase.
func (s Session) CheckCancel(now time.Time) OutcomeKind {
	if s.Status != StatusDecided {
		return s.CheckAsking(now)
	}
	if s.ReminderAt == nil || !now.Before(*s.ReminderAt) {
		return OutcomeRejectedExpired
	}
	return OutcomeAccepted
}

// CheckAnswer also verifies that a public button belongs to the bound post.
func (s Session) CheckAnswer(now time.Time, messageID string) OutcomeKind {
	if k := s.CheckAsking(now); k != OutcomeAccepted {
		return k
	}
	switch {
	case s.AskMessageID == "":
		return OutcomeRejectedPendingMsg
	case s.AskMessageID != messageID:
		return OutcomeRejectedStaleMsg
	default:
		return OutcomeAccepted
	}
}

// CheckCancelWeek is shared by the private preview and the locked confirmation.
func (s *WeeklySchedule) CheckCancelWeek() OutcomeKind {
	switch {
	case s != nil && s.AutoSessionID != "":
		return OutcomeRejectedConflict
	case s != nil && s.DisabledAt != nil:
		return OutcomeRejectedAlreadySet
	default:
		return OutcomeAccepted
	}
}

// DueTransition is the atomic state change, optional HeldEvent participant
// list, and optional outbox payload produced when a session timer is due.
type DueTransition struct {
	Session          Session
	HeldParticipants []MemberID
	Notice           *NoticePayload
}

// SettleDue evaluates an ASKING deadline or DECIDED reminder at snapshot now.
// ok is false when no timer is due or the persisted session lacks the data
// required to settle cleanly.
func (v SessionView) SettleDue(now time.Time, roster Roster) (DueTransition, bool) {
	now = now.In(JST)
	s := v.Session

	switch s.Status {
	case StatusAsking:
		if now.Before(s.DeadlineAt) {
			return DueTransition{}, false
		}
		return v.settleDeadline(now, roster), true
	case StatusDecided:
		if s.ReminderAt == nil || s.DecidedStartAt == nil || now.Before(*s.ReminderAt) {
			return DueTransition{}, false
		}
		return v.settleReminder(now, roster)
	case StatusCompleted, StatusPostponed, StatusSkipped:
		return DueTransition{}, false
	default:
		return DueTransition{}, false
	}
}

// settleDeadline decides an ASKING session at its deadline. It is held at the
// latest chosen time when every roster member chose a time, and cancelled or
// postponed otherwise. A start too close for the reminder completes it at once.
func (v SessionView) settleDeadline(now time.Time, roster Roster) DueTransition {
	s := v.Session
	participants, ok := rosterParticipants(v.Responses, roster)
	slot, slotOK := StartSlot(roster, v.Responses)
	if !ok || !slotOK {
		closed, notice := s.closeCancelled(now, CancelReasonDeadlineUnanswered)
		return DueTransition{Session: closed, Notice: &notice}
	}
	s.DecidedStartAt = new(StartTimeOf(s.CandidateDate, slot))
	s.ReminderAt = new(ReminderOf(s.CandidateDate, slot))
	s.Status = StatusDecided
	var held []MemberID
	if s.ReminderAt.Sub(now) < ReminderOmitThreshold {
		s.Status, s.ReminderSentAt = StatusCompleted, new(now)
		held = participantIDs(participants)
	}
	notice := sessionNotice(s, NoticeKindDecided)
	notice.StartAt = s.DecidedStartAt
	notice.Participants = participants
	return DueTransition{Session: s, HeldParticipants: held, Notice: &notice}
}

// settleReminder completes a DECIDED session at its reminder time and records
// who held it. The reminder is sent only while the start is still ahead.
func (v SessionView) settleReminder(now time.Time, roster Roster) (DueTransition, bool) {
	s := v.Session
	participants, ok := rosterParticipants(v.Responses, roster)
	if !ok {
		// Responses are frozen once ASKING closes; fall back to them if
		// the configured roster changed before recovery.
		participants, ok = frozenParticipants(v.Responses)
	}
	if !ok {
		return DueTransition{}, false
	}
	s.Status, s.ReminderSentAt = StatusCompleted, new(now)
	held := participantIDs(participants)
	if !now.Before(*s.DecidedStartAt) {
		return DueTransition{Session: s, HeldParticipants: held}, true
	}
	notice := sessionNotice(s, NoticeKindReminder)
	notice.StartAt = new(s.DecidedStartAt.In(JST))
	notice.Participants = make([]NoticeParticipant, len(held))
	for i, id := range held {
		notice.Participants[i] = NoticeParticipant{MemberID: id}
	}
	return DueTransition{Session: s, HeldParticipants: held, Notice: &notice}, true
}

// CloseAbsent settles a confirmed absence and builds the parent session's notice.
func (s Session) CloseAbsent(now time.Time) (Session, NoticePayload) {
	return s.closeCancelled(now, CancelReasonAbsent)
}

// CloseCancel transitions an active session to COMPLETED for /cancel and
// builds its mandatory public cancellation notice.
func (s Session) CloseCancel(actor MemberID) (Session, NoticePayload) {
	s.Status, s.CancelReason = StatusCompleted, CancelReasonManualCancelled
	p := sessionNotice(s, NoticeKindManualCancelled)
	p.CandidateDate = s.CandidateDate.String()
	p.ActorUserID = actor
	return s, p
}

// PostponedChild builds the Saturday recruitment spawned when a Friday weekly
// auto session is postponed. It inherits the parent's week key rather than
// recomputing it from Saturday's date.
func (s Session) PostponedChild() (Session, bool) {
	if s.Status != StatusPostponed {
		return Session{}, false
	}
	date := s.CandidateDate.AddDays(1)
	return Session{
		WeekKey:         s.WeekKey,
		CandidateDate:   date,
		Source:          SourcePostponed,
		ParentSessionID: s.ID,
		PostponeCount:   MaxPostponeCount,
		ChannelID:       s.ChannelID,
		Status:          StatusAsking,
		DeadlineAt:      DeadlineOf(date),
	}, true
}

func (s Session) closeCancelled(now time.Time, reason CancelReason) (Session, NoticePayload) {
	s.Status, s.CancelReason = StatusCompleted, reason
	if s.Source == SourcePostponed {
		s.CancelReason = CancelReasonSaturdayCancelled
	}
	kind := NoticeKindCancelled
	if s.Source == SourceWeeklyAuto && s.CandidateDate.Weekday() == time.Friday && now.Before(DeadlineOf(s.CandidateDate.AddDays(1))) {
		s.Status, kind = StatusPostponed, NoticeKindPostponed
	}
	p := sessionNotice(s, kind)
	p.CancelReason = s.CancelReason
	return s, p
}

func sessionNotice(s Session, kind NoticeKind) NoticePayload {
	p := NoticePayload{Kind: kind, SessionID: s.ID}
	if s.LegacyID != "" && s.LegacyID != string(s.ID) {
		p.LegacyID = s.LegacyID
	}
	return p
}

// rosterParticipants returns all four configured roster members with their
// time choices in roster order, ignoring any unrelated rows on migrated sessions.
func rosterParticipants(responses []Response, roster Roster) ([]NoticeParticipant, bool) {
	if len(roster.Members) != FixedMemberCount {
		return nil, false
	}
	participants := make([]NoticeParticipant, 0, FixedMemberCount)
	for _, m := range roster.Members {
		choice := MemberChoice(responses, m.UserID)
		if _, ok := choice.Slot(); !ok {
			return nil, false
		}
		participants = append(participants, NoticeParticipant{MemberID: m.UserID, Choice: choice})
	}
	return participants, true
}

// frozenParticipants returns the four distinct timed responders persisted in
// responses without depending on the current roster configuration.
func frozenParticipants(responses []Response) ([]NoticeParticipant, bool) {
	var timed []NoticeParticipant
	for _, r := range responses {
		if _, ok := r.Choice.Slot(); !ok {
			continue
		}
		if slices.ContainsFunc(timed, func(p NoticeParticipant) bool { return p.MemberID == r.MemberID }) {
			continue
		}
		timed = append(timed, NoticeParticipant{MemberID: r.MemberID, Choice: r.Choice})
	}
	if len(timed) != FixedMemberCount {
		return nil, false
	}
	return timed, true
}

func participantIDs(participants []NoticeParticipant) []MemberID {
	ids := make([]MemberID, len(participants))
	for i, p := range participants {
		ids[i] = p.MemberID
	}
	return ids
}
