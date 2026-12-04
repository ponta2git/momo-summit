package attendance

import "time"

// Domain specification constants fixed by docs/requirements.md and docs/contracts.md.
const (
	FixedMemberCount            = 4
	AskHour                     = 8
	DeadlineHour                = 21
	DeadlineMinute              = 30
	ReminderLead                = 15 * time.Minute
	ReminderOmitThreshold       = 10 * time.Minute
	MaxPostponeCount            = 1
	MaxDeliveryAttempts         = 10
	StartupFailedRecoveryWindow = 24 * time.Hour
)

// MemberID identifies a fixed participant by Discord user ID snowflake.
type MemberID string

// SessionID identifies a session by its canonical UUID string.
type SessionID string

// Status represents a session lifecycle state in PostgreSQL.
type Status string

const (
	StatusAsking    Status = "ASKING"
	StatusDecided   Status = "DECIDED"
	StatusCompleted Status = "COMPLETED"
	StatusPostponed Status = "POSTPONED"
	StatusSkipped   Status = "SKIPPED"
)

// Source identifies how a session was created. Values match the momo-db
// sessions_source_check constraint.
type Source string

const (
	SourceManual     Source = "manual"
	SourceWeeklyAuto Source = "weekly_auto"
	SourcePostponed  Source = "postponed"
	SourceLegacy     Source = "legacy"
)

// Choice represents one of the five attendance buttons.
type Choice string

const (
	ChoiceT2200  Choice = "T2200"
	ChoiceT2230  Choice = "T2230"
	ChoiceT2300  Choice = "T2300"
	ChoiceT2330  Choice = "T2330"
	ChoiceAbsent Choice = "ABSENT"
)

// Slot represents a confirmed start time slot.
type Slot string

const (
	Slot2200 Slot = "22:00"
	Slot2230 Slot = "22:30"
	Slot2300 Slot = "23:00"
	Slot2330 Slot = "23:30"
)

// Clock returns the JST hour and minute corresponding to s.
func (s Slot) Clock() (hour, minute int) {
	switch s {
	case Slot2200:
		return 22, 0
	case Slot2230:
		return 22, 30
	case Slot2300:
		return 23, 0
	case Slot2330:
		return 23, 30
	default:
		return 22, 0
	}
}

// CancelReason records why a session ended without holding an event.
type CancelReason string

const (
	CancelReasonNone               CancelReason = ""
	CancelReasonAbsent             CancelReason = "absent"
	CancelReasonDeadlineUnanswered CancelReason = "deadline_unanswered"
	CancelReasonSaturdayCancelled  CancelReason = "saturday_cancelled"
	CancelReasonManualCancelled    CancelReason = "manual_cancelled"
)

// Member represents a fixed participant from configuration.
type Member struct {
	UserID      MemberID
	DisplayName string
	Index       int
}

// Roster is the fixed ordered list of 4 participants.
type Roster struct {
	Members []Member
}

// MemberIndex returns the 0-based roster index for safe structured logging.
func (r Roster) MemberIndex(id MemberID) (int, bool) {
	for _, m := range r.Members {
		if m.UserID == id {
			return m.Index, true
		}
	}
	return -1, false
}

// UserIDs returns all participant user IDs as plain strings.
func (r Roster) UserIDs() []string {
	ids := make([]string, len(r.Members))
	for i, m := range r.Members {
		ids[i] = string(m.UserID)
	}
	return ids
}

// Session represents a persisted attendance session.
type Session struct {
	ID              SessionID
	LegacyID        string
	WeekKey         WeekKey
	CandidateDate   Date
	Source          Source
	ParentSessionID SessionID
	PostponeCount   int
	Status          Status
	CancelReason    CancelReason
	ChannelID       string
	AskMessageID    string
	DeadlineAt      time.Time
	DecidedStartAt  *time.Time
	ReminderAt      *time.Time
	ReminderSentAt  *time.Time
}

// Response represents a member's latest answer for a session.
type Response struct {
	MemberID   MemberID
	Choice     Choice
	AnsweredAt time.Time
}

// WeeklySchedule represents the weekly Friday auto-ask schedule row.
type WeeklySchedule struct {
	WeekKey       WeekKey
	AutoSessionID SessionID
	DisabledAt    *time.Time
	DisabledBy    MemberID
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

// SessionView bundles a session and its responses for pure UI rendering.
type SessionView struct {
	Session   Session
	Responses []Response
}

// StatusSnapshot holds the read-only snapshot rendered by /status.
type StatusSnapshot struct {
	Week           WeekKey
	WeeklySchedule *WeeklySchedule
	ActiveSession  *SessionView
}

// AnswerInput carries a validated button answer to the write engine.
type AnswerInput struct {
	SessionLegacyID string
	MessageID       string
	Actor           MemberID
	Choice          Choice
}

// ConfirmAbsentInput carries a validated absence confirmation to the write engine.
type ConfirmAbsentInput struct {
	SessionLegacyID string
	Actor           MemberID
}

// ConfirmCancelInput carries a validated /cancel confirmation to the write engine.
type ConfirmCancelInput struct {
	SessionLegacyID string
	Actor           MemberID
}

// ConfirmCancelWeekInput carries a validated /cancel_week confirmation.
type ConfirmCancelWeekInput struct {
	WeekKey WeekKey
	Actor   MemberID
}

// WeeklyAskKind classifies the result of evaluating Friday auto-ask creation.
type WeeklyAskKind string

const (
	WeeklyAskCreated              WeeklyAskKind = "created"
	WeeklyAskSkippedOutsideWindow WeeklyAskKind = "skipped_outside_window"
	WeeklyAskSkippedDisabled      WeeklyAskKind = "skipped_disabled"
	WeeklyAskSkippedAlreadyExists WeeklyAskKind = "skipped_already_exists"
	WeeklyAskSkippedOccupied      WeeklyAskKind = "skipped_occupied"
)

// WeeklyAskOutcome reports the deterministic outcome of EnsureWeeklyAsk.
type WeeklyAskOutcome struct {
	Kind      WeeklyAskKind
	SessionID SessionID
}

// OutcomeKind classifies common business outcomes for user commands.
type OutcomeKind string

const (
	OutcomeAccepted           OutcomeKind = "accepted"
	OutcomeRejectedNotFound   OutcomeKind = "rejected_not_found"
	OutcomeRejectedNotActive  OutcomeKind = "rejected_not_active"
	OutcomeRejectedExpired    OutcomeKind = "rejected_expired"
	OutcomeRejectedStaleMsg   OutcomeKind = "rejected_stale_message"
	OutcomeRejectedPendingMsg OutcomeKind = "rejected_pending_message"
	OutcomeRejectedConflict   OutcomeKind = "rejected_conflict"
	OutcomeRejectedAlreadySet OutcomeKind = "rejected_already_set"
)

// CommandOutcome summarizes a write-engine command outcome.
type CommandOutcome struct {
	Kind            OutcomeKind
	DirtySessionIDs []SessionID
}

// DueOutcome summarizes sessions modified by deadline or reminder processing.
type DueOutcome struct {
	DirtySessionIDs []SessionID
}

// DeliveryConfirmKind classifies the result of recording a Discord send in DB.
type DeliveryConfirmKind string

const (
	DeliveryConfirmed               DeliveryConfirmKind = "confirmed"
	DeliveryAlreadyDeliveredSameMsg DeliveryConfirmKind = "already_delivered_same_message"
	DeliveryAlreadyTerminal         DeliveryConfirmKind = "already_terminal"
)

// DeliveryConfirmOutcome reports the outcome of CompleteDelivery.
type DeliveryConfirmOutcome struct {
	Kind           DeliveryConfirmKind
	DirtySessionID SessionID
}
