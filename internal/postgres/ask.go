package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"momo-summit/internal/attendance"
)

// Ask creates the manual session and its mandatory public post atomically.
// The partial unique indexes arbitrate concurrent requests for a day or active slot.
func (s *Store) Ask(ctx context.Context, now time.Time, channelID string) (attendance.CommandOutcome, error) {
	date := attendance.DateFromTime(now)
	deadline := attendance.DeadlineOf(date)
	if !now.Before(deadline) {
		return attendance.CommandOutcome{Kind: attendance.OutcomeRejectedExpired}, nil
	}

	var out attendance.CommandOutcome
	err := s.inTx(ctx, "ask", func(ctx context.Context, tx *sql.Tx) error {
		id, err := newCanonicalUUID()
		if err != nil {
			return err
		}
		const insert = `
INSERT INTO public.sessions (id, legacy_id, week_key, candidate_date_iso, source, status,
                             channel_id, deadline_at, created_at, updated_at)
VALUES ($1::uuid, $1::text, $2::text, $3::date, 'manual', 'ASKING', $4::text,
        $5::timestamptz, $6::timestamptz, $6::timestamptz)
ON CONFLICT DO NOTHING`
		n, err := execRowsAffected(ctx, tx, insert, id, attendance.WeekKeyFromTime(now).String(), date.String(), channelID, deadline, now)
		if err != nil {
			return err
		}
		if n == 0 {
			out.Kind = attendance.OutcomeRejectedConflict
			return nil
		}
		if err := enqueueNotice(ctx, tx, now, attendance.NoticePayload{
			Kind: attendance.NoticeKindAsk, SessionID: attendance.SessionID(id), CandidateDate: date.String(),
		}); err != nil {
			return err
		}
		out.Kind = attendance.OutcomeAccepted
		return nil
	})
	return out, err
}

// Answer locks the session before checking its status, cutoff and canonical
// post. Concurrent transitions and answers therefore see one committed order.
func (s *Store) Answer(ctx context.Context, now time.Time, in attendance.AnswerInput) (attendance.CommandOutcome, error) {
	if _, ok := in.Choice.Slot(); !ok {
		return attendance.CommandOutcome{}, &Error{Op: "answer", Kind: ErrorKindInternal}
	}

	var out attendance.CommandOutcome
	err := s.inTx(ctx, "answer", func(ctx context.Context, tx *sql.Tx) error {
		var session attendance.Session
		err := tx.QueryRowContext(ctx, `
SELECT id::text, status, deadline_at, COALESCE(ask_message_id, '')
  FROM public.sessions WHERE legacy_id = $1::text FOR UPDATE`, in.SessionLegacyID).Scan(
			&session.ID, &session.Status, &session.DeadlineAt, &session.AskMessageID)
		if errors.Is(err, sql.ErrNoRows) {
			out.Kind = attendance.OutcomeRejectedNotFound
			return nil
		}
		if err != nil {
			return err
		}
		out.Kind = session.CheckAnswer(now, in.MessageID)
		if out.Kind != attendance.OutcomeAccepted {
			return nil
		}
		id, err := newCanonicalUUID()
		if err != nil {
			return err
		}
		const upsert = `
INSERT INTO public.responses (id, legacy_id, session_id, member_id, choice, answered_at)
VALUES ($1::uuid, $1::text, $2::uuid, (SELECT id FROM public.members WHERE user_id = $3::text),
        $4::text, $5::timestamptz)
ON CONFLICT (session_id, member_id) DO UPDATE
   SET choice = EXCLUDED.choice, answered_at = EXCLUDED.answered_at`
		if _, err := tx.ExecContext(ctx, upsert, id, string(session.ID), string(in.Actor), string(in.Choice), now); err != nil {
			return err
		}
		// Preserve the redraw target even if the commit reply is lost.
		out.DirtySessionIDs = []attendance.SessionID{session.ID}
		return nil
	})
	return out, err
}
