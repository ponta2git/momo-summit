package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"momo-summit/internal/attendance"
)

// All SQL touching public.discord_notifications lives exclusively in this file
// (plus the startup cutover check in cutover.go) and hardcodes family = 'attendance'.
const (
	// The scalar subquery gives one timer row even when there is no active
	// session. Select the head before considering its due time or payload.
	queryWorkScheduleSQL = `
SELECT timer.session_at, h.next_attempt_at, COALESCE(h.id, ''), COALESCE(h.dedupe_key, ''),
       COALESCE(h.payload::text, ''), COALESCE(h.attempt_count, 0), COALESCE(h.max_attempts, 0)
  FROM (SELECT (SELECT CASE status WHEN 'ASKING' THEN deadline_at ELSE reminder_at END
                  FROM public.sessions WHERE status IN ('ASKING', 'DECIDED')) AS session_at) AS timer
  LEFT JOIN (SELECT id, dedupe_key, payload, next_attempt_at, attempt_count, max_attempts
               FROM public.discord_notifications
              WHERE family = 'attendance' AND status = 'PENDING'
              ORDER BY created_at, id LIMIT 1) AS h ON true`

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

// LoadWorkSchedule gets the active session timer and the FIFO head in one
// round trip, from the same PostgreSQL statement snapshot.
func (s *Store) LoadWorkSchedule(ctx context.Context) (attendance.WorkSchedule, error) {
	ctx, cancel := context.WithTimeout(ctx, s.opts.PeekTimeout)
	defer cancel()

	var sessionAt, attemptAt sql.NullTime
	var head attendance.OutboxItem
	err := s.db.QueryRowContext(ctx, queryWorkScheduleSQL).Scan(&sessionAt, &attemptAt,
		&head.ID, &head.DedupeKey, &head.PayloadJSON, &head.AttemptCount, &head.MaxAttempts)
	if err != nil {
		return attendance.WorkSchedule{}, classifyError("load_work_schedule", err)
	}
	work := attendance.WorkSchedule{SessionAt: sessionAt.Time}
	if attemptAt.Valid {
		head.NextAttemptAt = attemptAt.Time
		work.Head = &head
	}
	return work, nil
}

// requeueRecentFailed returns unpurged FAILED attendance notifications created
// within attendance.StartupFailedRecoveryWindow to PENDING as the same rows with
// a fresh attempt budget. Older FAILED rows and CANCELLED rows stay terminal.
func requeueRecentFailed(ctx context.Context, tx *sql.Tx, now time.Time) (int, error) {
	return execRowsAffected(ctx, tx, queryRecoverRecentFailedSQL, now, now.Add(-attendance.StartupFailedRecoveryWindow))
}

// cancelClosedAsk retires only the unsent recruitment post for this session.
func cancelClosedAsk(ctx context.Context, tx *sql.Tx, now time.Time, legacyID string) error {
	return cancelSessionNotices(ctx, tx, now, legacyID, attendance.NotificationCancelSessionClosed, attendance.NoticeKindAsk)
}

func cancelSessionNotices(ctx context.Context, tx *sql.Tx, now time.Time, legacyID string, reason attendance.NotificationCancelReason, kinds ...attendance.NoticeKind) error {
	keys := make([]string, len(kinds))
	for i, kind := range kinds {
		keys[i] = attendance.SessionDedupeKey(legacyID, kind)
	}
	_, err := tx.ExecContext(ctx, `
UPDATE public.discord_notifications
   SET status = 'CANCELLED', cancel_reason = $3::text,
       terminal_at = $2::timestamptz, updated_at = $2::timestamptz
 WHERE family = 'attendance' AND dedupe_key = ANY($1::text[])
   AND (status = 'PENDING' OR (status = 'FAILED' AND purged_at IS NULL))`,
		keys, now, string(reason))
	return err
}

func enqueueNotice(ctx context.Context, tx *sql.Tx, now time.Time, payload attendance.NoticePayload) error {
	body, hash, err := payload.MarshalPayload()
	if err != nil {
		return err
	}
	noticeID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	const insert = `
INSERT INTO public.discord_notifications (id, family, kind, dedupe_key, payload, payload_hash,
                                          status, next_attempt_at, created_at, updated_at)
VALUES ($1::text, 'attendance', 'send_message', $2::text, $3::jsonb, $4::text,
        'PENDING', $5::timestamptz, $5::timestamptz, $5::timestamptz)`
	_, err = tx.ExecContext(ctx, insert, noticeID.String(), payload.SessionKey(), body, hash, now)
	return err
}

// CompleteDelivery locks the session before the notification, matching the
// lock order of session transitions. Only the winning delivery may bind a post.
func (s *Store) CompleteDelivery(ctx context.Context, now time.Time, in attendance.DeliveryConfirm) (attendance.DeliveryConfirmOutcome, error) {
	var out attendance.DeliveryConfirmOutcome
	err := s.inTx(ctx, "complete_delivery", func(ctx context.Context, tx *sql.Tx) error {
		var saved sql.NullString
		if in.IsInitialAsk {
			err := tx.QueryRowContext(ctx, `
SELECT ask_message_id FROM public.sessions WHERE id = $1::uuid FOR UPDATE`, string(in.SessionID)).Scan(&saved)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		n, err := execRowsAffected(ctx, tx, `
UPDATE public.discord_notifications
   SET status = 'DELIVERED', attempt_count = attempt_count + 1, last_error = NULL,
       delivered_at = $2::timestamptz, terminal_at = $2::timestamptz, updated_at = $2::timestamptz
 WHERE family = 'attendance' AND id = $1::text AND status = 'PENDING'`, in.NotificationID, now)
		if err != nil {
			return err
		}
		if n == 0 {
			out.Kind = attendance.DeliveryAlreadyTerminal
			if saved.Valid && saved.String == in.MessageID {
				out.Kind = attendance.DeliveryAlreadyDeliveredSameMsg
			}
			return nil
		}
		out.Kind = attendance.DeliveryConfirmed
		if in.IsInitialAsk && !saved.Valid {
			_, err = tx.ExecContext(ctx, `
UPDATE public.sessions SET ask_message_id = $2::text, updated_at = $3::timestamptz
 WHERE id = $1::uuid AND ask_message_id IS NULL`, string(in.SessionID), in.MessageID, now)
		}
		return err
	})
	return out, err
}

// FailDelivery counts the attempt exactly once for this pending revision.
func (s *Store) FailDelivery(ctx context.Context, now time.Time, in attendance.DeliveryFailure) error {
	return s.inTx(ctx, "fail_delivery", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
UPDATE public.discord_notifications
   SET attempt_count = attempt_count + 1, last_error = $3::text, updated_at = $2::timestamptz,
       status = CASE WHEN $4::boolean THEN 'FAILED' ELSE 'PENDING' END,
       terminal_at = CASE WHEN $4::boolean THEN $2::timestamptz END,
       next_attempt_at = CASE WHEN $4::boolean THEN next_attempt_at ELSE $5::timestamptz END
 WHERE family = 'attendance' AND id = $1::text AND status = 'PENDING' AND attempt_count = $6::integer`,
			in.NotificationID, now, in.ErrorCode, in.Permanent, in.NextAttemptAt, in.AttemptCount)
		return err
	})
}

// CancelExpiredNotification transitions a stale PENDING reminder past start_at
// to CANCELLED (reminder_expired) without sending.
func (s *Store) CancelExpiredNotification(ctx context.Context, now time.Time, id string) error {
	return s.inTx(ctx, "cancel_expired_notification", func(txCtx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(
			txCtx,
			queryCancelExpiredNotificationSQL,
			id,
			now,
			string(attendance.NotificationCancelReminderExpired),
		)
		return err
	})
}

// PurgeHistory purges up to batchLimit terminal attendance notifications older
// than 30 days along with any legacy discord_notification_parts child rows.
func (s *Store) PurgeHistory(_ context.Context, _ time.Time, _ int) (int, error) {
	return 0, ErrNotImplemented
}
