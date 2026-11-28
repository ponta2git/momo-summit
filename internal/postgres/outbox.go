package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"momo-summit/internal/attendance"
)

// All SQL touching public.discord_notifications lives exclusively in this file
// (plus the startup cutover check in schema.go) and hardcodes family = 'attendance'.
const (
	queryPeekHeadPendingSQL = `
SELECT id, dedupe_key, payload::text, next_attempt_at, attempt_count, max_attempts, created_at
  FROM public.discord_notifications
 WHERE family = 'attendance'
   AND status = 'PENDING'
 ORDER BY created_at ASC, id ASC
 LIMIT 1`

	// The recovery window includes rows created exactly 24 hours ago.
	queryRecoverRecentFailedSQL = `
UPDATE public.discord_notifications
   SET status = 'PENDING',
       attempt_count = 0,
       retry_cycle = retry_cycle + 1,
       last_error = NULL,
       terminal_at = NULL,
       next_attempt_at = $1::timestamptz,
       updated_at = $1::timestamptz
 WHERE family = 'attendance'
   AND status = 'FAILED'
   AND purged_at IS NULL
   AND created_at >= $2::timestamptz`

	queryCancelExpiredNotificationSQL = `
UPDATE public.discord_notifications
   SET status = 'CANCELLED',
       cancel_reason = $3::text,
       terminal_at = $2::timestamptz,
       updated_at = $2::timestamptz
 WHERE family = 'attendance'
   AND id = $1::text
   AND status = 'PENDING'`
)

// PeekHeadPending returns the head-of-line PENDING attendance notification
// without filtering by next_attempt_at so retries are never overtaken.
func (s *Store) PeekHeadPending(ctx context.Context) (*attendance.OutboxItem, bool, error) {
	peekCtx, cancel := context.WithTimeout(ctx, s.opts.PeekTimeout)
	defer cancel()

	var item attendance.OutboxItem
	err := s.db.QueryRowContext(peekCtx, queryPeekHeadPendingSQL).Scan(
		&item.ID,
		&item.DedupeKey,
		&item.PayloadJSON,
		&item.NextAttemptAt,
		&item.AttemptCount,
		&item.MaxAttempts,
		&item.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, classifyError("peek_head_pending", err)
	}
	return &item, true, nil
}

// requeueRecentFailed returns unpurged FAILED attendance notifications created
// within attendance.StartupFailedRecoveryWindow to PENDING as the same rows with
// a fresh attempt budget. Older FAILED rows and CANCELLED rows stay terminal.
func requeueRecentFailed(ctx context.Context, tx *sql.Tx, now time.Time) (int, error) {
	return execRowsAffected(ctx, tx, queryRecoverRecentFailedSQL, now, now.Add(-attendance.StartupFailedRecoveryWindow))
}

// CompleteDelivery marks a PENDING attendance notification DELIVERED and, for
// initial ask posts, saves sessions.ask_message_id in the same transaction.
func (s *Store) CompleteDelivery(_ context.Context, _ time.Time, _ attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error) {
	return attendance.DeliveryConfirmOutcome{}, ErrNotImplemented
}

// FailDelivery records either a retry backoff or terminal FAILED status.
func (s *Store) FailDelivery(_ context.Context, _ time.Time, _ attendance.DeliveryFailure) error {
	return ErrNotImplemented
}

// CancelExpiredNotification transitions a stale PENDING reminder past start_at
// to CANCELLED (reminder_expired) without sending.
func (s *Store) CancelExpiredNotification(ctx context.Context, now time.Time, id string) error {
	return s.inTx(ctx, "cancel_expired_notification", func(txCtx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(
			txCtx,
			queryCancelExpiredNotificationSQL,
			id,
			now,
			string(attendance.NotificationCancelReminderExpired),
		); err != nil {
			return classifyError("cancel_expired_notification", err)
		}
		return nil
	})
}

// PurgeHistory purges up to batchLimit terminal attendance notifications older
// than 30 days along with any legacy discord_notification_parts child rows.
func (s *Store) PurgeHistory(_ context.Context, _ time.Time, _ int) (int, error) {
	return 0, ErrNotImplemented
}

// NextWake computes min(head PENDING next_attempt_at, active deadline/reminder, next Friday 08:00 JST).
func (s *Store) NextWake(_ context.Context, _ time.Time) (time.Time, error) {
	return time.Time{}, ErrNotImplemented
}
