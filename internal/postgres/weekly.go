package postgres

import (
	"context"
	"database/sql"
	"time"

	"momo-summit/internal/attendance"
)

// lockWeek serializes the first decision even when there is no row to lock yet.
// Both weekly operations take this lock before touching sessions or notices.
// Callers that skip or reject return errRollbackTx so no empty row is committed.
func lockWeek(ctx context.Context, tx *sql.Tx, now time.Time, week attendance.WeekKey) (*attendance.WeeklySchedule, error) {
	_, err := tx.ExecContext(ctx, `
INSERT INTO public.weekly_ask_schedules (week_key, created_at, updated_at)
VALUES ($1::text, $2::timestamptz, $2::timestamptz)
ON CONFLICT (week_key) DO NOTHING`, week.String(), now)
	if err != nil {
		return nil, err
	}
	schedule, err := readWeeklySchedule(tx.QueryRowContext(ctx, queryWeeklyScheduleSQL+" FOR UPDATE", week.String()), week)
	if err != nil {
		return nil, err
	}
	if schedule == nil {
		return nil, &Error{Op: "lock_week", Kind: ErrorKindInternal}
	}
	return schedule, nil
}

// ConfirmCancelWeek stops this week's Friday auto-ask while it has not been
// created or stopped yet, and enqueues the public stop notice. A confirmation
// pinned to a previous week is rejected as expired.
func (s *Store) ConfirmCancelWeek(ctx context.Context, now time.Time, in attendance.ConfirmCancelWeekInput) (attendance.CommandOutcome, error) {
	if in.WeekKey != attendance.WeekKeyFromTime(now) {
		return attendance.CommandOutcome{Kind: attendance.OutcomeRejectedExpired}, nil
	}
	var out attendance.CommandOutcome
	err := s.inTx(ctx, "confirm_cancel_week", func(ctx context.Context, tx *sql.Tx) error {
		schedule, err := lockWeek(ctx, tx, now, in.WeekKey)
		if err != nil {
			return err
		}
		if out.Kind = schedule.CheckCancelWeek(); out.Kind != attendance.OutcomeAccepted {
			return errRollbackTx
		}
		n, err := execRowsAffected(ctx, tx, `
UPDATE public.weekly_ask_schedules
   SET disabled_at = $2::timestamptz, disabled_by = $3::text, updated_at = $2::timestamptz
 WHERE week_key = $1::text AND disabled_at IS NULL AND auto_session_id IS NULL`, in.WeekKey.String(), now, string(in.Actor))
		if err != nil {
			return err
		}
		if n != 1 {
			return &Error{Op: "disable_locked_week", Kind: ErrorKindInternal}
		}
		return enqueueNotice(ctx, tx, now, attendance.NoticePayload{
			Kind: attendance.NoticeKindWeeklyAskDisabled, WeekKey: in.WeekKey.String(), ActorUserID: in.Actor,
		})
	})
	return out, err
}

// EnsureWeeklyAsk creates this week's Friday auto-ask session and its
// recruitment post inside the Friday window unless the week was stopped,
// already has one, or another session occupies the slot.
func (s *Store) EnsureWeeklyAsk(ctx context.Context, now time.Time, channelID string) (attendance.WeeklyAskOutcome, error) {
	if !attendance.InWeeklyAskWindow(now) {
		return attendance.WeeklyAskOutcome{Kind: attendance.WeeklyAskSkippedOutsideWindow}, nil
	}
	var out attendance.WeeklyAskOutcome
	err := s.inTx(ctx, "ensure_weekly_ask", func(ctx context.Context, tx *sql.Tx) error {
		week := attendance.WeekKeyFromTime(now)
		schedule, err := lockWeek(ctx, tx, now, week)
		if err != nil {
			return err
		}
		if schedule.DisabledAt != nil {
			out.Kind = attendance.WeeklyAskSkippedDisabled
			return errRollbackTx
		}
		if schedule.AutoSessionID != "" {
			out.Kind = attendance.WeeklyAskSkippedAlreadyExists
			return errRollbackTx
		}
		date := attendance.DateFromTime(now)
		id, err := insertAskingSession(ctx, tx, now, attendance.Session{
			WeekKey: week, CandidateDate: date, Source: attendance.SourceWeeklyAuto, ChannelID: channelID,
		})
		if err != nil {
			return err
		}
		if id == "" {
			out.Kind = attendance.WeeklyAskSkippedOccupied
			return errRollbackTx
		}
		n, err := execRowsAffected(ctx, tx, `
UPDATE public.weekly_ask_schedules
   SET auto_session_id = $2::uuid, updated_at = $3::timestamptz
 WHERE week_key = $1::text AND disabled_at IS NULL AND auto_session_id IS NULL`, week.String(), string(id), now)
		if err != nil {
			return err
		}
		if n != 1 {
			return &Error{Op: "bind_locked_week", Kind: ErrorKindInternal}
		}
		out = attendance.WeeklyAskOutcome{Kind: attendance.WeeklyAskCreated, SessionID: id}
		return enqueueAsk(ctx, tx, now, id, date)
	})
	return out, err
}
