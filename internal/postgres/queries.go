package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"momo-summit/internal/attendance"
)

const (
	queryWeeklyScheduleSQL = `
SELECT COALESCE(auto_session_id::text, ''), disabled_at, COALESCE(disabled_by, '')
  FROM public.weekly_ask_schedules
 WHERE week_key = $1::text`

	// A left join keeps the session even before the first response. Both
	// predicates below select at most one session (sessions_active_unique or PK).
	selectSessionViewSQL = `
SELECT s.id::text, s.legacy_id, s.week_key, s.candidate_date_iso::text, s.source,
       COALESCE(s.parent_session_id::text, ''), s.postpone_count, s.status, COALESCE(s.cancel_reason, ''),
       s.channel_id, COALESCE(s.ask_message_id, ''), s.deadline_at, s.decided_start_at,
       s.reminder_at, s.reminder_sent_at, COALESCE(m.user_id, ''), COALESCE(r.choice, ''), r.answered_at
  FROM public.sessions AS s
  LEFT JOIN public.responses AS r ON r.session_id = s.id
  LEFT JOIN public.members AS m ON m.id = r.member_id`

	queryActiveSessionSQL = selectSessionViewSQL + `
 WHERE s.status IN ('ASKING', 'DECIDED')
 ORDER BY m.user_id`

	querySessionByIDSQL = selectSessionViewSQL + `
 WHERE s.id = $1::uuid
 ORDER BY m.user_id`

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
   AND parent.ask_message_id IS NOT NULL
   AND parent.source <> 'legacy'`
)

// Interaction previews and confirmations read the same fields. Only the
// write path locks, and it addresses exactly the legacy ID shown in the dialog.
const selectInteractionSessionSQL = `
SELECT id::text, legacy_id, source, week_key, candidate_date_iso::text, status, channel_id, deadline_at, reminder_at, COALESCE(ask_message_id, '')
  FROM public.sessions`

// readInteractionSession scans the columns selectInteractionSessionSQL lists,
// which are what answer and confirmation checks, their dialogs and the close
// transitions read. ParentSessionID, PostponeCount, CancelReason,
// DecidedStartAt and ReminderSentAt stay zero.
func readInteractionSession(row *sql.Row) (attendance.Session, error) {
	var session attendance.Session
	var week, date string
	var reminderAt sql.NullTime
	if err := row.Scan(&session.ID, &session.LegacyID, &session.Source, &week, &date, &session.Status,
		&session.ChannelID, &session.DeadlineAt, &reminderAt, &session.AskMessageID); err != nil {
		return session, err
	}
	if err := decodeSession(&session, week, date); err != nil {
		return attendance.Session{}, err
	}
	session.ReminderAt = jstPtr(reminderAt)
	return session, nil
}

func lockInteractionSession(ctx context.Context, tx *sql.Tx, legacyID string) (attendance.Session, error) {
	return readInteractionSession(tx.QueryRowContext(ctx, selectInteractionSessionSQL+`
 WHERE legacy_id = $1::text FOR UPDATE`, legacyID))
}

// LoadActiveSession reads the current target for an ephemeral confirmation preview.
func (s *Store) LoadActiveSession(ctx context.Context) (*attendance.Session, error) {
	var session attendance.Session
	err := s.withReadSlot(ctx, "load_active_session", func(ctx context.Context) error {
		var err error
		session, err = readInteractionSession(s.db.QueryRowContext(ctx, selectInteractionSessionSQL+`
 WHERE status IN ('ASKING', 'DECIDED')`))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || session.ID == "" {
		return nil, err
	}
	return &session, nil
}

// LoadWeeklySchedule reads just the target week for a /cancel_week preview.
func (s *Store) LoadWeeklySchedule(ctx context.Context, week attendance.WeekKey) (*attendance.WeeklySchedule, error) {
	var schedule *attendance.WeeklySchedule
	err := s.withReadSlot(ctx, "load_weekly_schedule", func(ctx context.Context) error {
		var err error
		schedule, err = readWeeklySchedule(s.db.QueryRowContext(ctx, queryWeeklyScheduleSQL, week.String()), week)
		return err
	})
	return schedule, err
}

// LoadStatusSnapshot reads this week's Friday auto-ask schedule and the active
// session with its responses from one consistent snapshot for /status.
func (s *Store) LoadStatusSnapshot(ctx context.Context, week attendance.WeekKey) (attendance.StatusSnapshot, error) {
	snap := attendance.StatusSnapshot{Week: week}
	err := s.inReadTx(ctx, "load_status_snapshot", func(txCtx context.Context, tx *sql.Tx) error {
		var err error
		snap.WeeklySchedule, err = readWeeklySchedule(tx.QueryRowContext(txCtx, queryWeeklyScheduleSQL, week.String()), week)
		if err != nil {
			return err
		}
		snap.ActiveSession, err = querySessionView(txCtx, tx, queryActiveSessionSQL)
		return err
	})
	if err != nil {
		return attendance.StatusSnapshot{}, err
	}
	return snap, nil
}

// LoadSessionView loads a session and its responses from one consistent
// snapshot. found is false when no session has the given ID.
func (s *Store) LoadSessionView(ctx context.Context, id attendance.SessionID) (attendance.SessionView, bool, error) {
	var view *attendance.SessionView
	err := s.withReadSlot(ctx, "load_session_view", func(readCtx context.Context) error {
		var err error
		view, err = querySessionView(readCtx, s.db, querySessionByIDSQL, string(id))
		return err
	})
	if err != nil || view == nil {
		return attendance.SessionView{}, false, err
	}
	return *view, true, nil
}

// LoadStartupRenderTargets returns up to 2 sessions to re-render at startup:
// the latest session with ask_message_id set and its parent session when that
// has ask_message_id too. Legacy sessions are excluded.
func (s *Store) LoadStartupRenderTargets(ctx context.Context) ([]attendance.SessionID, error) {
	var ids []attendance.SessionID
	err := s.withReadSlot(ctx, "load_startup_render_targets", func(readCtx context.Context) error {
		var latest, parent attendance.SessionID
		err := s.db.QueryRowContext(readCtx, queryStartupRenderTargetsSQL).Scan(&latest, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ids = append(ids, latest)
		if parent != "" {
			ids = append(ids, parent)
		}
		return nil
	})
	return ids, err
}

func readWeeklySchedule(row *sql.Row, week attendance.WeekKey) (*attendance.WeeklySchedule, error) {
	schedule := attendance.WeeklySchedule{WeekKey: week}
	var disabledAt sql.NullTime
	err := row.Scan(&schedule.AutoSessionID, &disabledAt, &schedule.DisabledBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	schedule.DisabledAt = jstPtr(disabledAt)
	return &schedule, nil
}

// queryer is the query method shared by *sql.DB and *sql.Tx.
type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// querySessionView runs a selectSessionViewSQL query and reads the joined rows
// of one session. It returns nil when no session matches. A row with NULL
// answered_at means the session has no answers yet.
func querySessionView(ctx context.Context, q queryer, query string, args ...any) (*attendance.SessionView, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var (
		view                                       attendance.SessionView
		weekKey, candidateDate                     string
		decidedStartAt, reminderAt, reminderSentAt sql.NullTime
	)
	sess := &view.Session
	for rows.Next() {
		var response attendance.Response
		var answeredAt sql.NullTime
		if err := rows.Scan(
			&sess.ID, &sess.LegacyID, &weekKey, &candidateDate, &sess.Source,
			&sess.ParentSessionID, &sess.PostponeCount, &sess.Status, &sess.CancelReason,
			&sess.ChannelID, &sess.AskMessageID, &sess.DeadlineAt, &decidedStartAt,
			&reminderAt, &reminderSentAt, &response.MemberID, &response.Choice, &answeredAt,
		); err != nil {
			return nil, err
		}
		if answeredAt.Valid {
			response.AnsweredAt = answeredAt.Time.In(attendance.JST)
			view.Responses = append(view.Responses, response)
		}
	}
	if err := rows.Err(); err != nil || sess.ID == "" {
		return nil, err
	}
	if err := decodeSession(sess, weekKey, candidateDate); err != nil {
		return nil, err
	}
	sess.DecidedStartAt = jstPtr(decidedStartAt)
	sess.ReminderAt = jstPtr(reminderAt)
	sess.ReminderSentAt = jstPtr(reminderSentAt)
	return &view, nil
}

// decodeSession completes a scanned session: it parses the text forms of
// week_key and candidate_date_iso and expresses the deadline in JST.
func decodeSession(s *attendance.Session, weekKey, candidateDate string) error {
	var err error
	if s.WeekKey, err = attendance.ParseWeekKey(weekKey); err != nil {
		return &Error{Op: "decode_session_week_key", Kind: ErrorKindInternal}
	}
	if s.CandidateDate, err = attendance.ParseDate(candidateDate); err != nil {
		return &Error{Op: "decode_session_candidate_date", Kind: ErrorKindInternal}
	}
	s.DeadlineAt = s.DeadlineAt.In(attendance.JST)
	return nil
}

func jstPtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.In(attendance.JST)
	return &v
}
