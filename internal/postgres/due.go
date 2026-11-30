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
		if err != nil {
			return err
		}
		next, kind := view.SettleDue(now, roster)
		prev := view.Session.Status
		if next.Status == prev {
			return &Error{Op: "invalid_due_session", Kind: ErrorKindInternal}
		}
		n, err := execRowsAffected(ctx, tx, `
UPDATE public.sessions
   SET status = $3::text, cancel_reason = NULLIF($4::text, ''), decided_start_at = $5::timestamptz,
       reminder_at = $6::timestamptz, reminder_sent_at = $7::timestamptz, updated_at = $8::timestamptz
 WHERE id = $1::uuid AND status = $2::text
   AND (CASE WHEN status = 'ASKING' THEN deadline_at ELSE reminder_at END) <= $8::timestamptz`,
			string(id), string(prev), string(next.Status), string(next.CancelReason),
			next.DecidedStartAt, next.ReminderAt, next.ReminderSentAt, now)
		if err != nil || n == 0 {
			return err
		}
		if prev == attendance.StatusAsking {
			if err := cancelClosedAsk(ctx, tx, now, next.LegacyID); err != nil {
				return err
			}
		}
		if err := recordDueOutcome(ctx, tx, now, *view, roster, next, kind); err != nil {
			return err
		}
		// Retain the target even if the commit acknowledgement is lost.
		out.DirtySessionIDs = []attendance.SessionID{id}
		return nil
	})
	return out, err
}

// recordDueOutcome writes only the history and notification required by this transition.
func recordDueOutcome(ctx context.Context, tx *sql.Tx, now time.Time, view attendance.SessionView, roster attendance.Roster, next attendance.Session, kind attendance.NoticeKind) error {
	p := attendance.NoticePayload{Kind: kind, SessionID: next.ID, StartAt: next.DecidedStartAt, CancelReason: next.CancelReason}
	if next.LegacyID != string(next.ID) {
		p.LegacyID = next.LegacyID
	}
	if next.CancelReason == attendance.CancelReasonNone {
		p.Participants = eventParticipants(view, roster)
		if len(p.Participants) != attendance.FixedMemberCount {
			return &Error{Op: "held_event_participant_count", Kind: ErrorKindInternal}
		}
		if next.Status == attendance.StatusCompleted {
			if err := saveHeldEvent(ctx, tx, now, next, p.Participants); err != nil {
				return err
			}
		}
	}
	if kind == "" {
		return nil
	}
	if kind == attendance.NoticeKindReminder {
		for i := range p.Participants {
			p.Participants[i].Choice = ""
		}
	}
	return enqueueNotice(ctx, tx, now, p)
}

func eventParticipants(view attendance.SessionView, roster attendance.Roster) []attendance.NoticeParticipant {
	if view.Session.Status == attendance.StatusDecided {
		// Responses are frozen once ASKING closes. On recovery these same
		// responders identify the participants independently of today's config.
		var timed []attendance.NoticeParticipant
		for _, r := range view.Responses {
			if _, ok := r.Choice.Slot(); ok {
				timed = append(timed, attendance.NoticeParticipant{MemberID: r.MemberID, Choice: r.Choice})
			}
		}
		if len(timed) == attendance.FixedMemberCount {
			return timed
		}
	}
	// Use the same four answers and order as the deadline decision. This
	// also excludes unrelated response rows on migrated sessions.
	var participants []attendance.NoticeParticipant
	for _, m := range roster.Members {
		choice := attendance.MemberChoice(view.Responses, m.UserID)
		if _, ok := choice.Slot(); ok {
			participants = append(participants, attendance.NoticeParticipant{MemberID: m.UserID, Choice: choice})
		}
	}
	return participants
}

func saveHeldEvent(ctx context.Context, tx *sql.Tx, now time.Time, session attendance.Session, participants []attendance.NoticeParticipant) error {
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
	userIDs := make([]string, 0, len(participants))
	for _, p := range participants {
		userIDs = append(userIDs, string(p.MemberID))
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
