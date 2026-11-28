package postgres

import (
	"context"
	"database/sql"
	"time"

	"momo-summit/internal/attendance"
)

const (
	// Existing rows keep id and legacy_id; only display_name follows the configuration.
	queryRenameMembersSQL = `
UPDATE public.members AS m
   SET display_name = c.display_name
  FROM unnest($1::text[], $2::text[]) AS c(user_id, display_name)
 WHERE m.user_id = c.user_id
   AND m.display_name IS DISTINCT FROM c.display_name`

	// New members store the canonical UUID string as legacy_id. Rows of past
	// members absent from the configuration are never deleted or reused.
	queryInsertMembersSQL = `
INSERT INTO public.members (id, legacy_id, user_id, display_name, created_at)
SELECT c.id::uuid, c.id, c.user_id, c.display_name, $4::timestamptz
  FROM unnest($1::text[], $2::text[], $3::text[]) AS c(id, user_id, display_name)
ON CONFLICT (user_id) DO NOTHING`
)

// RecoverStartup synchronizes the fixed members non-destructively and requeues
// unpurged FAILED attendance notifications created within the last 24 hours,
// in one transaction.
func (s *Store) RecoverStartup(ctx context.Context, roster attendance.Roster, now time.Time) (attendance.StartupRecovery, error) {
	const op = "recover_startup"

	n := len(roster.Members)
	ids := make([]string, n)
	userIDs := make([]string, n)
	names := make([]string, n)
	for i, m := range roster.Members {
		id, err := newCanonicalUUID()
		if err != nil {
			return attendance.StartupRecovery{}, &Error{Op: op, Kind: ErrorKindInternal}
		}
		ids[i] = id
		userIDs[i] = string(m.UserID)
		names[i] = m.DisplayName
	}

	var out attendance.StartupRecovery
	err := s.inTx(ctx, op, func(txCtx context.Context, tx *sql.Tx) error {
		renamed, err := execRowsAffected(txCtx, tx, queryRenameMembersSQL, userIDs, names)
		if err != nil {
			return classifyError(op, err)
		}
		added, err := execRowsAffected(txCtx, tx, queryInsertMembersSQL, ids, userIDs, names, now)
		if err != nil {
			return classifyError(op, err)
		}
		recovered, err := requeueRecentFailed(txCtx, tx, now)
		if err != nil {
			return classifyError(op, err)
		}
		out = attendance.StartupRecovery{
			MembersAdded:         added,
			MembersRenamed:       renamed,
			RecoveredFailedCount: recovered,
		}
		return nil
	})
	if err != nil {
		return attendance.StartupRecovery{}, err
	}
	return out, nil
}

func execRowsAffected(ctx context.Context, tx *sql.Tx, query string, args ...any) (int, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}
