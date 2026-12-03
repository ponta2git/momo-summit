package postgres

import (
	"context"
	"time"

	"momo-summit/internal/attendance"
)

// ConfirmCancelWeek disables this week's uncreated Friday auto-ask and enqueues the stop notice.
func (s *Store) ConfirmCancelWeek(_ context.Context, _ time.Time, _ attendance.ConfirmCancelWeekInput) (attendance.CommandOutcome, error) {
	return attendance.CommandOutcome{}, ErrNotImplemented
}

// EnsureWeeklyAsk creates Friday's weekly auto-ask when within Fri 08:00-21:30 JST and eligible.
func (s *Store) EnsureWeeklyAsk(_ context.Context, _ time.Time) (attendance.WeeklyAskOutcome, error) {
	return attendance.WeeklyAskOutcome{}, ErrNotImplemented
}
