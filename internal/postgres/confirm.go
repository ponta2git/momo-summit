package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"momo-summit/internal/attendance"
)

// ConfirmAbsent saves the response and closes the pinned recruitment atomically.
func (s *Store) ConfirmAbsent(ctx context.Context, now time.Time, in attendance.ConfirmAbsentInput) (attendance.CommandOutcome, error) {
	return s.confirmClosure(ctx, now, in.SessionLegacyID, in.Actor, attendance.CancelReasonAbsent)
}

// ConfirmCancel closes the pinned recruitment or reminder wait.
func (s *Store) ConfirmCancel(ctx context.Context, now time.Time, in attendance.ConfirmCancelInput) (attendance.CommandOutcome, error) {
	return s.confirmClosure(ctx, now, in.SessionLegacyID, in.Actor, attendance.CancelReasonManualCancelled)
}

func (s *Store) confirmClosure(ctx context.Context, now time.Time, legacyID string, actor attendance.MemberID, reason attendance.CancelReason) (attendance.CommandOutcome, error) {
	var out attendance.CommandOutcome
	err := s.inTx(ctx, "confirm_closure", func(ctx context.Context, tx *sql.Tx) error {
		session, err := lockInteractionSession(ctx, tx, legacyID)
		if errors.Is(err, sql.ErrNoRows) {
			out.Kind = attendance.OutcomeRejectedNotFound
			return nil
		}
		if err != nil {
			return err
		}
		if reason == attendance.CancelReasonManualCancelled {
			out.Kind = session.CheckCancel(now)
		} else {
			out.Kind = session.CheckAsking(now)
		}
		if out.Kind != attendance.OutcomeAccepted {
			return nil
		}
		closed, notice := session.CloseUnheld(reason, actor)
		n, err := execRowsAffected(ctx, tx, `
UPDATE public.sessions SET status = 'COMPLETED', cancel_reason = $3::text, updated_at = $4::timestamptz
 WHERE id = $1::uuid AND status = $2::text
   AND (CASE WHEN status = 'ASKING' THEN deadline_at ELSE reminder_at END) > $4::timestamptz`,
			string(session.ID), string(session.Status), string(closed.CancelReason), now)
		if err != nil {
			return err
		}
		if n == 0 {
			out.Kind = attendance.OutcomeRejectedExpired
			return nil
		}
		if reason == attendance.CancelReasonAbsent {
			if err := saveResponse(ctx, tx, now, session.ID, actor, attendance.ChoiceAbsent); err != nil {
				return err
			}
			err = cancelClosedAsk(ctx, tx, now, legacyID)
		} else {
			err = cancelSessionNotices(ctx, tx, now, legacyID, attendance.NotificationCancelSessionCancelled, attendance.SessionNoticeKinds()...)
		}
		if err != nil {
			return err
		}
		if err := enqueueNotice(ctx, tx, now, notice); err != nil {
			return err
		}
		out.DirtySessionIDs = []attendance.SessionID{session.ID}
		return nil
	})
	return out, err
}
