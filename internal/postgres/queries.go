package postgres

import (
	"context"

	"momo-summit/internal/attendance"
)

// LoadStatusSnapshot loads a consistent read-only snapshot for /status.
func (s *Store) LoadStatusSnapshot(ctx context.Context, _ attendance.WeekKey) (attendance.StatusSnapshot, error) {
	var snap attendance.StatusSnapshot
	err := s.withReadSlot(ctx, func(context.Context) error {
		return ErrNotImplemented
	})
	return snap, err
}

// LoadSessionView loads a session and its responses for UI rendering or preview validation.
func (s *Store) LoadSessionView(ctx context.Context, _ attendance.SessionID) (attendance.SessionView, bool, error) {
	var view attendance.SessionView
	err := s.withReadSlot(ctx, func(context.Context) error {
		return ErrNotImplemented
	})
	return view, false, err
}

// LoadStartupRenderTargets returns up to 2 sessions with ask_message_id set
// (the latest session and its parent session if present) for startup render healing.
func (s *Store) LoadStartupRenderTargets(ctx context.Context) ([]attendance.SessionID, error) {
	var ids []attendance.SessionID
	err := s.withReadSlot(ctx, func(context.Context) error {
		return ErrNotImplemented
	})
	return ids, err
}
