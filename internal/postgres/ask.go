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
		id, err := insertAskingSession(ctx, tx, now, attendance.Session{
			WeekKey: attendance.WeekKeyFromTime(now), CandidateDate: date, Source: attendance.SourceManual, ChannelID: channelID,
		})
		if err != nil {
			return err
		}
		if id == "" {
			out.Kind = attendance.OutcomeRejectedConflict
			return nil
		}
		if err := enqueueAsk(ctx, tx, now, id, date); err != nil {
			return err
		}
		out.Kind = attendance.OutcomeAccepted
		return nil
	})
	return out, err
}

// All three recruitment paths contend for the same unique active and date slots.
// An empty ID means another session already occupies a slot.
func insertAskingSession(ctx context.Context, tx *sql.Tx, now time.Time, s attendance.Session) (attendance.SessionID, error) {
	id, err := newCanonicalUUID()
	if err != nil {
		return "", err
	}
	n, err := execRowsAffected(ctx, tx, `
INSERT INTO public.sessions (id, legacy_id, week_key, candidate_date_iso, source, parent_session_id,
                             postpone_count, status, channel_id, deadline_at, created_at, updated_at)
VALUES ($1::uuid, $1::text, $2::text, $3::date, $4::text, NULLIF($5::text, '')::uuid,
        $6::integer, 'ASKING', $7::text, $8::timestamptz, $9::timestamptz, $9::timestamptz)
ON CONFLICT DO NOTHING`, id, s.WeekKey.String(), s.CandidateDate.String(), string(s.Source), string(s.ParentSessionID),
		s.PostponeCount, s.ChannelID, attendance.DeadlineOf(s.CandidateDate), now)
	if err != nil || n == 0 {
		return "", err
	}
	return attendance.SessionID(id), nil
}

func enqueueAsk(ctx context.Context, tx *sql.Tx, now time.Time, id attendance.SessionID, date attendance.Date) error {
	return enqueueNotice(ctx, tx, now, attendance.NoticePayload{Kind: attendance.NoticeKindAsk, SessionID: id, CandidateDate: date.String()})
}

// Answer locks the session before checking its status, cutoff and canonical
// post. Concurrent transitions and answers therefore see one committed order.
func (s *Store) Answer(ctx context.Context, now time.Time, in attendance.AnswerInput) (attendance.CommandOutcome, error) {
	if _, ok := in.Choice.Slot(); !ok {
		return attendance.CommandOutcome{}, &Error{Op: "answer", Kind: ErrorKindInternal}
	}

	var out attendance.CommandOutcome
	err := s.inTx(ctx, "answer", func(ctx context.Context, tx *sql.Tx) error {
		session, err := lockInteractionSession(ctx, tx, in.SessionLegacyID)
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
		if err := saveResponse(ctx, tx, now, session.ID, in.Actor, in.Choice); err != nil {
			return err
		}
		// Preserve the redraw target even if the commit reply is lost.
		out.DirtySessionIDs = []attendance.SessionID{session.ID}
		return nil
	})
	return out, err
}

func saveResponse(ctx context.Context, tx *sql.Tx, now time.Time, id attendance.SessionID, actor attendance.MemberID, choice attendance.Choice) error {
	responseID, err := newCanonicalUUID()
	if err != nil {
		return err
	}
	const upsert = `
INSERT INTO public.responses (id, legacy_id, session_id, member_id, choice, answered_at)
VALUES ($1::uuid, $1::text, $2::uuid, (SELECT id FROM public.members WHERE user_id = $3::text),
        $4::text, $5::timestamptz)
ON CONFLICT (session_id, member_id) DO UPDATE
   SET choice = EXCLUDED.choice, answered_at = EXCLUDED.answered_at`
	_, err = tx.ExecContext(ctx, upsert, responseID, string(id), string(actor), string(choice), now)
	return err
}
