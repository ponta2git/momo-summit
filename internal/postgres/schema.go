package postgres

import (
	"context"
)

// The shared schema itself is checked against the momo-db DDL in CI and by the
// migration history before deployment approval, not at startup.
const queryCutoverResidualsSQL = `
SELECT
  EXISTS (
    SELECT 1 FROM public.sessions
     WHERE status IN ('POSTPONE_VOTING', 'CANCELLED')
  ) AS has_legacy_active_sessions,
  EXISTS (
    SELECT 1 FROM public.discord_notifications
     WHERE family = 'attendance' AND status = 'IN_FLIGHT'
  ) AS has_inflight_attendance_notifications`

// CheckCutoverResiduals fails with ErrPrecondition while the shared DB still
// holds state only the legacy summit bot can finish: sessions in its
// POSTPONE_VOTING or CANCELLED states, or claimed IN_FLIGHT attendance
// notifications. Temporary safeguard for the cutover period.
func (s *Store) CheckCutoverResiduals(ctx context.Context) error {
	const op = "check_cutover"
	queryCtx, cancel := context.WithTimeout(ctx, s.opts.TxTimeout)
	defer cancel()

	var hasLegacySessions, hasInFlight bool
	if err := s.db.QueryRowContext(queryCtx, queryCutoverResidualsSQL).Scan(&hasLegacySessions, &hasInFlight); err != nil {
		return classifyError(op, err)
	}
	switch {
	case hasLegacySessions:
		return &Error{Op: op + "_legacy_sessions", Kind: ErrorKindPrecondition}
	case hasInFlight:
		return &Error{Op: op + "_inflight_notifications", Kind: ErrorKindPrecondition}
	default:
		return nil
	}
}
