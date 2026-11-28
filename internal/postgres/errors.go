package postgres

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgconn"
)

// ErrPrecondition marks a fatal startup DB precondition failure (invalid
// connection config, legacy cutover residual, or permanent auth/permission
// SQLSTATE).
var ErrPrecondition = errors.New("database precondition failed")

// ErrNotImplemented marks an architecture skeleton method awaiting feature implementation.
var ErrNotImplemented = errors.New("postgres method not yet implemented")

// ErrorKind classifies sanitized PostgreSQL adapter errors.
type ErrorKind string

const (
	ErrorKindPrecondition ErrorKind = "precondition"
	ErrorKindTransient    ErrorKind = "transient"
	ErrorKindInternal     ErrorKind = "internal"
)

// Error wraps PostgreSQL failures without exposing DSNs, query parameters,
// raw driver diagnostics, or PgError details.
type Error struct {
	Op       string
	Kind     ErrorKind
	SQLState string
}

// Error implements error using only sanitized operation, kind, and SQLSTATE.
func (e *Error) Error() string {
	if e.SQLState != "" {
		return fmt.Sprintf("postgres %s: %s (sqlstate %s)", e.Op, e.Kind, e.SQLState)
	}
	return fmt.Sprintf("postgres %s: %s", e.Op, e.Kind)
}

// Unwrap exposes ErrPrecondition only for fatal precondition errors so callers
// can inspect errors.Is(err, postgres.ErrPrecondition) without accessing raw driver errors.
func (e *Error) Unwrap() error {
	if e.Kind == ErrorKindPrecondition {
		return ErrPrecondition
	}
	return nil
}

// LogValue implements slog.LogValuer with safe structured fields.
func (e *Error) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("op", e.Op),
		slog.String("err_kind", string(e.Kind)),
	}
	if e.SQLState != "" {
		attrs = append(attrs, slog.String("sqlstate", e.SQLState))
	}
	return slog.GroupValue(attrs...)
}

// isFatalSQLState enumerates the exact PostgreSQL SQLSTATE codes treated as
// permanent startup precondition failures. All other errors retry in-process.
func isFatalSQLState(code string) bool {
	switch code {
	case "28P01", // invalid_password
		"28000", // invalid_authorization_specification
		"3D000", // invalid_catalog_name
		"42501": // insufficient_privilege
		return true
	default:
		return false
	}
}

func classifyError(op string, err error) error {
	if err == nil {
		return nil
	}
	if existing, ok := errors.AsType[*Error](err); ok {
		return existing
	}
	if errors.Is(err, ErrPrecondition) {
		return &Error{Op: op, Kind: ErrorKindPrecondition}
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
		code := pgErr.SQLState()
		if isFatalSQLState(code) {
			return &Error{Op: op, Kind: ErrorKindPrecondition, SQLState: code}
		}
		return &Error{Op: op, Kind: ErrorKindTransient, SQLState: code}
	}
	return &Error{Op: op, Kind: ErrorKindTransient}
}
