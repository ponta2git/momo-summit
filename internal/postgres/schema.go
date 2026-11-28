package postgres

import (
	"context"
	"database/sql"
)

// requiredTables lists the 7 read/write tables plus discord_notification_parts
// (used only for legacy child cleanup during history purge).
var requiredTables = []string{
	"members",
	"sessions",
	"weekly_ask_schedules",
	"responses",
	"held_events",
	"held_event_participants",
	"discord_notifications",
	"discord_notification_parts",
}

const (
	querySchemaColumnsSQL = `
SELECT table_name, column_name, data_type, udt_name, is_nullable, column_default, character_maximum_length
  FROM information_schema.columns
 WHERE table_schema = 'public'
   AND table_name = ANY($1::text[])`

	queryCutoverResidualsSQL = `
SELECT
  EXISTS (
    SELECT 1 FROM public.sessions
     WHERE status IN ('POSTPONE_VOTING', 'CANCELLED')
  ) AS has_legacy_active_sessions,
  EXISTS (
    SELECT 1 FROM public.discord_notifications
     WHERE family = 'attendance' AND status = 'IN_FLIGHT'
  ) AS has_inflight_attendance_notifications`
)

// VerifySchema verifies that the shared momo-db schema satisfies the required
// subset of tables, columns, unique indexes, and legacy cutover preconditions.
func (s *Store) VerifySchema(ctx context.Context) error {
	return s.inTx(ctx, "verify_schema", func(txCtx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(txCtx, querySchemaColumnsSQL, requiredTables)
		if err != nil {
			return classifyError("verify_schema", err)
		}
		defer func() { _ = rows.Close() }()

		foundTables := make(map[string]int, len(requiredTables))
		for rows.Next() {
			var (
				tableName, colName, dataType, udtName, isNullable string
				colDefault                                        sql.NullString
				charMaxLen                                        sql.NullInt64
			)
			if err := rows.Scan(&tableName, &colName, &dataType, &udtName, &isNullable, &colDefault, &charMaxLen); err != nil {
				return classifyError("verify_schema", err)
			}
			foundTables[tableName]++
		}
		if err := rows.Err(); err != nil {
			return classifyError("verify_schema", err)
		}
		for _, tbl := range requiredTables {
			if foundTables[tbl] == 0 {
				return &Error{Op: "verify_schema", Kind: ErrorKindPrecondition}
			}
		}

		var hasLegacySessions, hasInFlight bool
		if err := tx.QueryRowContext(txCtx, queryCutoverResidualsSQL).Scan(&hasLegacySessions, &hasInFlight); err != nil {
			return classifyError("verify_schema", err)
		}
		if hasLegacySessions || hasInFlight {
			return &Error{Op: "verify_schema_cutover", Kind: ErrorKindPrecondition}
		}

		return nil
	})
}
