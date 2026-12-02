package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"momo-summit/internal/attendance"
)

// ConfirmAbsent records an absence response, closes the pinned asking session,
// cancels its unsent recruitment post, and enqueues the cancellation notice.
func (s *Store) ConfirmAbsent(ctx context.Context, now time.Time, in attendance.ConfirmAbsentInput) (attendance.CommandOutcome, error) {
	var out attendance.CommandOutcome
	err := s.inTx(ctx, "confirm_absent", func(ctx context.Context, tx *sql.Tx) error {
		session, err := lockInteractionSession(ctx, tx, in.SessionLegacyID)
		if errors.Is(err, sql.ErrNoRows) {
			out.Kind = attendance.OutcomeRejectedNotFound
			return nil
		}
		if err != nil {
			return err
		}
		if out.Kind = session.CheckAsking(now); out.Kind != attendance.OutcomeAccepted {
			return nil
		}
		closed, notice := session.CloseAbsent()
		n, err := execRowsAffected(ctx, tx, `
UPDATE public.sessions SET status = 'COMPLETED', cancel_reason = $2::text, updated_at = $3::timestamptz
 WHERE id = $1::uuid AND status = 'ASKING' AND deadline_at > $3::timestamptz`,
			string(session.ID), string(closed.CancelReason), now)
		if err != nil {
			return err
		}
		if n == 0 {
			out.Kind = attendance.OutcomeRejectedExpired
			return nil
		}
		if err := saveResponse(ctx, tx, now, session.ID, in.Actor, attendance.ChoiceAbsent); err != nil {
			return err
		}
		if err := cancelClosedAsk(ctx, tx, now, session.LegacyID); err != nil {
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

// ConfirmCancel closes the pinned active session before its deadline or
// reminder, cancels its unsent attendance notices, and enqueues the cancel notice.
func (s *Store) ConfirmCancel(ctx context.Context, now time.Time, in attendance.ConfirmCancelInput) (attendance.CommandOutcome, error) {
	var out attendance.CommandOutcome
	err := s.inTx(ctx, "confirm_cancel", func(ctx context.Context, tx *sql.Tx) error {
		session, err := lockInteractionSession(ctx, tx, in.SessionLegacyID)
		if errors.Is(err, sql.ErrNoRows) {
			out.Kind = attendance.OutcomeRejectedNotFound
			return nil
		}
		if err != nil {
			return err
		}
		if out.Kind = session.CheckCancel(now); out.Kind != attendance.OutcomeAccepted {
			return nil
		}
		closed, notice := session.CloseCancel(in.Actor)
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
		if err := cancelSessionNotices(ctx, tx, now, session.LegacyID, attendance.NotificationCancelSessionCancelled, attendance.SessionNoticeKinds()...); err != nil {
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
