package postgres

import (
	"context"
	"time"

	"momo-summit/internal/attendance"
)

// RecoverStartup synchronizes the fixed 4 members non-destructively and
// requeues unpurged FAILED attendance notifications created within 24 hours.
func (s *Store) RecoverStartup(_ context.Context, _ attendance.Roster, _ time.Time) (attendance.StartupRecovery, error) {
	// Ensure newCanonicalUUID helper stays referenced and verified during skeleton phase.
	if _, err := newCanonicalUUID(); err != nil {
		return attendance.StartupRecovery{}, err
	}
	return attendance.StartupRecovery{}, ErrNotImplemented
}

// Ask creates a manual attendance session for today (JST) and enqueues its ask notification.
func (s *Store) Ask(_ context.Context, _ time.Time, _ attendance.MemberID) (attendance.CommandOutcome, error) {
	return attendance.CommandOutcome{}, ErrNotImplemented
}

// Answer records a participant's time-slot button response in a single transaction.
func (s *Store) Answer(_ context.Context, _ time.Time, _ attendance.AnswerInput) (attendance.CommandOutcome, error) {
	return attendance.CommandOutcome{}, ErrNotImplemented
}

// ConfirmAbsent records an absence confirmation and transitions the session (or postpones to Saturday).
func (s *Store) ConfirmAbsent(_ context.Context, _ time.Time, _ attendance.ConfirmAbsentInput) (attendance.CommandOutcome, error) {
	return attendance.CommandOutcome{}, ErrNotImplemented
}

// ConfirmCancel cancels an active session before its deadline/reminder without postponing.
func (s *Store) ConfirmCancel(_ context.Context, _ time.Time, _ attendance.ConfirmCancelInput) (attendance.CommandOutcome, error) {
	return attendance.CommandOutcome{}, ErrNotImplemented
}

// ConfirmCancelWeek disables this week's uncreated Friday auto-ask and enqueues the stop notice.
func (s *Store) ConfirmCancelWeek(_ context.Context, _ time.Time, _ attendance.ConfirmCancelWeekInput) (attendance.CommandOutcome, error) {
	return attendance.CommandOutcome{}, ErrNotImplemented
}

// ProcessDue settles due ASKING deadlines and due DECIDED reminders atomically.
func (s *Store) ProcessDue(_ context.Context, _ time.Time) (attendance.DueOutcome, error) {
	return attendance.DueOutcome{}, ErrNotImplemented
}

// EnsureWeeklyAsk creates Friday's weekly auto-ask when within Fri 08:00-21:30 JST and eligible.
func (s *Store) EnsureWeeklyAsk(_ context.Context, _ time.Time) (attendance.WeeklyAskOutcome, error) {
	return attendance.WeeklyAskOutcome{}, ErrNotImplemented
}
