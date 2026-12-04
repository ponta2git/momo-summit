package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"momo-summit/internal/attendance"
)

// ProcessDue settles at most one active session and commits its history and
// mandatory post with the transition. Answers take the same session lock.
func (s *Store) ProcessDue(ctx context.Context, now time.Time, roster attendance.Roster) (attendance.DueOutcome, error) {
	var out attendance.DueOutcome
	err := s.inTx(ctx, "process_due", func(ctx context.Context, tx *sql.Tx) error {
		var id attendance.SessionID
		err := tx.QueryRowContext(ctx, `
SELECT id::text FROM public.sessions
 WHERE (status = 'ASKING' AND deadline_at <= $1::timestamptz)
    OR (status = 'DECIDED' AND reminder_at <= $1::timestamptz)
 FOR UPDATE`, now).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}

		// A separate READ COMMITTED statement sees answers that committed
		// while the timer was waiting for the lock.
		view, err := readSessionView(tx.QueryContext(ctx, querySessionByIDSQL, string(id)))
		if err != nil || view == nil {
			return err
		}
		tr, ok := view.SettleDue(now, roster)
		if !ok {
			return &Error{Op: "invalid_due_session", Kind: ErrorKindInternal}
		}
		prev := view.Session.Status
		n, err := execRowsAffected(ctx, tx, `
UPDATE public.sessions
   SET status = $3::text, cancel_reason = NULLIF($4::text, ''), decided_start_at = $5::timestamptz,
       reminder_at = $6::timestamptz, reminder_sent_at = $7::timestamptz, updated_at = $8::timestamptz
 WHERE id = $1::uuid AND status = $2::text
   AND (CASE WHEN status = 'ASKING' THEN deadline_at ELSE reminder_at END) <= $8::timestamptz`,
			string(id), string(prev), string(tr.Session.Status), string(tr.Session.CancelReason),
			tr.Session.DecidedStartAt, tr.Session.ReminderAt, tr.Session.ReminderSentAt, now)
		if err != nil || n == 0 {
			return err
		}
		if len(tr.HeldParticipants) > 0 {
			if err := saveHeldEvent(ctx, tx, now, tr.Session, tr.HeldParticipants); err != nil {
				return err
			}
		}
		if prev == attendance.StatusAsking {
			if err := finishAsking(ctx, tx, now, tr.Session, *tr.Notice); err != nil {
				return err
			}
		} else if tr.Notice != nil {
			if err := enqueueNotice(ctx, tx, now, *tr.Notice); err != nil {
				return err
			}
		}
		// Retain the target even if the commit acknowledgement is lost.
		out.DirtySessionIDs = []attendance.SessionID{id}
		return nil
	})
	return out, err
}

// finishAsking is shared by confirmed absences and deadline settlement. The
// parent has released its active slot in this transaction. Reserve the child
// before locking outbox rows, then enqueue the parent's notice first for FIFO.
func finishAsking(ctx context.Context, tx *sql.Tx, now time.Time, parent attendance.Session, notice attendance.NoticePayload) error {
	var childID attendance.SessionID
	var date attendance.Date
	if parent.Status == attendance.StatusPostponed {
		date = parent.CandidateDate.AddDays(1)
		var err error
		childID, err = insertAskingSession(ctx, tx, now, attendance.Session{
			WeekKey: parent.WeekKey, CandidateDate: date, Source: attendance.SourcePostponed,
			ParentSessionID: parent.ID, PostponeCount: 1, ChannelID: parent.ChannelID,
		})
		if err != nil {
			return err
		}
		if childID == "" {
			return &Error{Op: "postponed_session_conflict", Kind: ErrorKindInternal}
		}
	}
	if err := cancelClosedAsk(ctx, tx, now, parent.LegacyID); err != nil {
		return err
	}
	if err := enqueueNotice(ctx, tx, now, notice); err != nil {
		return err
	}
	if childID != "" {
		return enqueueAsk(ctx, tx, now, childID, date)
	}
	return nil
}

func saveHeldEvent(ctx context.Context, tx *sql.Tx, now time.Time, session attendance.Session, participants []attendance.MemberID) error {
	id, err := newCanonicalUUID()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO public.held_events (id, legacy_id, session_id, held_date_iso, start_at, created_at)
VALUES ($1::uuid, $1::text, $2::uuid, $3::date, $4::timestamptz, $5::timestamptz)`,
		id, string(session.ID), session.CandidateDate.String(), session.DecidedStartAt, now)
	if err != nil {
		return err
	}
	userIDs := make([]string, len(participants))
	for i, memberID := range participants {
		userIDs[i] = string(memberID)
	}
	n, err := execRowsAffected(ctx, tx, `
INSERT INTO public.held_event_participants (held_event_id, member_id, created_at)
SELECT $1::uuid, id, $3::timestamptz FROM public.members WHERE user_id = ANY($2::text[])`,
		id, userIDs, now)
	if err == nil && n != attendance.FixedMemberCount {
		return &Error{Op: "held_event_participant_count", Kind: ErrorKindInternal}
	}
	return err
}
