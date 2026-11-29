package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"momo-summit/internal/attendance"
)

// sessionColumns lists the sessions columns read by scanSession, in order.
// Dates are read as text so the result does not depend on the DB TimeZone.
const sessionColumns = `s.id::text, s.legacy_id, s.week_key, s.candidate_date_iso::text, s.source,
       COALESCE(s.parent_session_id::text, ''), s.postpone_count, s.status, COALESCE(s.cancel_reason, ''),
       s.channel_id, COALESCE(s.ask_message_id, ''), s.deadline_at, s.decided_start_at,
       s.reminder_at, s.reminder_sent_at`

const (
	queryWeeklyScheduleSQL = `
SELECT COALESCE(auto_session_id::text, ''), disabled_at, COALESCE(disabled_by, '')
  FROM public.weekly_ask_schedules
 WHERE week_key = $1::text`

	// At most one session is active (sessions_active_unique).
	queryActiveSessionSQL = `
SELECT ` + sessionColumns + `
  FROM public.sessions AS s
 WHERE s.status IN ('ASKING', 'DECIDED')
 ORDER BY s.created_at ASC, s.id ASC
 LIMIT 1`

	querySessionByIDSQL = `
SELECT ` + sessionColumns + `
  FROM public.sessions AS s
 WHERE s.id = $1::uuid`

	queryResponsesSQL = `
SELECT m.user_id, r.choice, r.answered_at
  FROM public.responses AS r
  JOIN public.members AS m ON m.id = r.member_id
 WHERE r.session_id = $1::uuid
 ORDER BY m.user_id ASC`

	// The latest session the bot posted and its parent (a postponed Friday)
	// when that one was posted too. Legacy sessions were posted and last
	// edited by the old bot, so they are left as they are.
	queryStartupRenderTargetsSQL = `
SELECT latest.id::text, COALESCE(parent.id::text, '')
  FROM (SELECT id, parent_session_id
          FROM public.sessions
         WHERE ask_message_id IS NOT NULL
           AND source <> 'legacy'
         ORDER BY created_at DESC, id DESC
         LIMIT 1) AS latest
  LEFT JOIN public.sessions AS parent
    ON parent.id = latest.parent_session_id
   AND parent.ask_message_id IS NOT NULL`
)

// LoadStatusSnapshot reads this week's Friday auto-ask schedule and the active
// session with its responses from one consistent snapshot for /status.
func (s *Store) LoadStatusSnapshot(ctx context.Context, week attendance.WeekKey) (attendance.StatusSnapshot, error) {
	snap := attendance.StatusSnapshot{Week: week}
	err := s.inReadTx(ctx, "load_status_snapshot", func(txCtx context.Context, tx *sql.Tx) error {
		schedule, found, err := loadWeeklySchedule(txCtx, tx, week)
		if err != nil {
			return err
		}
		if found {
			snap.WeeklySchedule = &schedule
		}

		session, err := scanSession(tx.QueryRowContext(txCtx, queryActiveSessionSQL))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		responses, err := loadResponses(txCtx, tx, session.ID)
		if err != nil {
			return err
		}
		snap.ActiveSession = &attendance.SessionView{Session: session, Responses: responses}
		return nil
	})
	if err != nil {
		return attendance.StatusSnapshot{}, err
	}
	return snap, nil
}

// LoadSessionView loads a session and its responses from one consistent
// snapshot. found is false when no session has the given ID.
func (s *Store) LoadSessionView(ctx context.Context, id attendance.SessionID) (attendance.SessionView, bool, error) {
	var (
		view  attendance.SessionView
		found bool
	)
	err := s.inReadTx(ctx, "load_session_view", func(txCtx context.Context, tx *sql.Tx) error {
		session, err := scanSession(tx.QueryRowContext(txCtx, querySessionByIDSQL, string(id)))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		responses, err := loadResponses(txCtx, tx, session.ID)
		if err != nil {
			return err
		}
		view, found = attendance.SessionView{Session: session, Responses: responses}, true
		return nil
	})
	if err != nil {
		return attendance.SessionView{}, false, err
	}
	return view, found, nil
}

// LoadStartupRenderTargets returns up to 2 sessions to re-render at startup:
// the latest session with ask_message_id set and its parent session when that
// has ask_message_id too. Legacy sessions are excluded.
func (s *Store) LoadStartupRenderTargets(ctx context.Context) ([]attendance.SessionID, error) {
	var ids []attendance.SessionID
	err := s.inReadTx(ctx, "load_startup_render_targets", func(txCtx context.Context, tx *sql.Tx) error {
		var latest, parent string
		err := tx.QueryRowContext(txCtx, queryStartupRenderTargetsSQL).Scan(&latest, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ids = append(ids, attendance.SessionID(latest))
		if parent != "" {
			ids = append(ids, attendance.SessionID(parent))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func loadWeeklySchedule(ctx context.Context, tx *sql.Tx, week attendance.WeekKey) (attendance.WeeklySchedule, bool, error) {
	var (
		autoSessionID, disabledBy string
		disabledAt                sql.NullTime
	)
	err := tx.QueryRowContext(ctx, queryWeeklyScheduleSQL, week.String()).Scan(&autoSessionID, &disabledAt, &disabledBy)
	if errors.Is(err, sql.ErrNoRows) {
		return attendance.WeeklySchedule{}, false, nil
	}
	if err != nil {
		return attendance.WeeklySchedule{}, false, err
	}
	return attendance.WeeklySchedule{
		WeekKey:       week,
		AutoSessionID: attendance.SessionID(autoSessionID),
		DisabledAt:    jstPtr(disabledAt),
		DisabledBy:    attendance.MemberID(disabledBy),
	}, true, nil
}

func loadResponses(ctx context.Context, tx *sql.Tx, id attendance.SessionID) ([]attendance.Response, error) {
	rows, err := tx.QueryContext(ctx, queryResponsesSQL, string(id))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []attendance.Response
	for rows.Next() {
		var (
			r              attendance.Response
			userID, choice string
		)
		if err := rows.Scan(&userID, &choice, &r.AnsweredAt); err != nil {
			return nil, err
		}
		r.MemberID = attendance.MemberID(userID)
		r.Choice = attendance.Choice(choice)
		r.AnsweredAt = r.AnsweredAt.In(attendance.JST)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

// scanSession reads one row of sessionColumns. sql.ErrNoRows passes through.
func scanSession(row rowScanner) (attendance.Session, error) {
	var (
		sess                                               attendance.Session
		id, weekKey, candidateDate, source, parent, status string
		cancelReason                                       string
		decidedStartAt, reminderAt, reminderSentAt         sql.NullTime
	)
	if err := row.Scan(
		&id, &sess.LegacyID, &weekKey, &candidateDate, &source,
		&parent, &sess.PostponeCount, &status, &cancelReason,
		&sess.ChannelID, &sess.AskMessageID, &sess.DeadlineAt, &decidedStartAt,
		&reminderAt, &reminderSentAt,
	); err != nil {
		return attendance.Session{}, err
	}

	week, err := attendance.ParseWeekKey(weekKey)
	if err != nil {
		return attendance.Session{}, &Error{Op: "decode_session_week_key", Kind: ErrorKindInternal}
	}
	date, err := attendance.ParseDate(candidateDate)
	if err != nil {
		return attendance.Session{}, &Error{Op: "decode_session_candidate_date", Kind: ErrorKindInternal}
	}

	sess.ID = attendance.SessionID(id)
	sess.WeekKey = week
	sess.CandidateDate = date
	sess.Source = attendance.Source(source)
	sess.ParentSessionID = attendance.SessionID(parent)
	sess.Status = attendance.Status(status)
	sess.CancelReason = attendance.CancelReason(cancelReason)
	sess.DeadlineAt = sess.DeadlineAt.In(attendance.JST)
	sess.DecidedStartAt = jstPtr(decidedStartAt)
	sess.ReminderAt = jstPtr(reminderAt)
	sess.ReminderSentAt = jstPtr(reminderSentAt)
	return sess, nil
}

func jstPtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.In(attendance.JST)
	return &v
}
